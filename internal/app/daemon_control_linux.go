//go:build linux

package app

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

//go:embed sovrel-daemon.service
var daemonUnit []byte

const daemonUnitPath = "/etc/systemd/system/sovrel-daemon.service"

func systemctl(ctx context.Context, args ...string) error {
	command := exec.CommandContext(ctx, "systemctl", args...)
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(string(output)), err)
	}
	return nil
}

func requireDaemonSystemd() error {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return errors.New("daemon enable and disable require root on a systemd Linux installation")
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("an active systemd instance is required; on DSM run daemon run from a boot-up task")
	}
	return nil
}

func installDaemonUnit(account string) (bool, error) {
	unit := daemonUnit
	if account == "root" {
		unit = bytes.ReplaceAll(daemonUnit, []byte("User=sovrel\nGroup=sovrel\n"), []byte("User=root\nGroup=root\n"))
		// Keep the installed state directory's ownership. systemd would
		// otherwise recursively chown existing vault and cache files.
		unit = bytes.ReplaceAll(unit, []byte("StateDirectory=sovrel\nStateDirectoryMode=0700\n"), nil)
	}
	if info, err := os.Lstat(daemonUnitPath); err == nil {
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("refusing non-regular systemd unit %s", daemonUnitPath)
		}
		current, err := os.ReadFile(daemonUnitPath)
		if err != nil {
			return false, err
		}
		if bytes.Equal(current, unit) {
			return false, nil
		}
		if !bytes.HasPrefix(current, []byte("# Managed by Sovrel.")) {
			return false, fmt.Errorf("existing %s was not installed by Sovrel", daemonUnitPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(daemonUnitPath), ".sovrel-daemon-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0644); err != nil {
		tmp.Close()
		return false, err
	}
	if _, err := tmp.Write(unit); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), daemonUnitPath); err != nil {
		return false, err
	}
	return true, nil
}

func checkAgentAccountAccess(ctx context.Context, c Config, configPath, account string) error {
	if account == "root" {
		return nil
	}
	if c.CacheDir == "" {
		return errors.New("cache_dir is not configured")
	}
	cacheAccessPath := c.CacheDir
	for {
		if _, err := os.Stat(cacheAccessPath); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(cacheAccessPath)
		if parent == cacheAccessPath {
			return fmt.Errorf("no accessible parent for cache directory %s", c.CacheDir)
		}
		cacheAccessPath = parent
	}
	for _, item := range []struct{ path, flag, description string }{
		{configPath, "-r", "configuration"},
		{c.LocalVault, "-r", "local vault"},
		{c.SecretFile, "-r", "local secret"},
		{cacheAccessPath, "-w", "cache directory or its parent"},
		{cacheAccessPath, "-x", "cache directory or its parent"},
	} {
		if item.path == "" {
			return fmt.Errorf("%s is not configured", item.description)
		}
		if err := exec.CommandContext(ctx, "runuser", "-u", account, "--", "/usr/bin/test", item.flag, item.path).Run(); err != nil {
			return fmt.Errorf("%s cannot access %s (%s); adjust permissions or use agent enable --user root", account, item.description, item.path)
		}
	}
	if backupScheduleLabel(c) != "off" {
		for _, job := range c.Jobs {
			if job.Database != nil && job.Database.DefaultsFile != "" {
				if err := exec.CommandContext(ctx, "runuser", "-u", account, "--", "/usr/bin/test", "-r", job.Database.DefaultsFile).Run(); err != nil {
					return fmt.Errorf("%s cannot read database credentials %s; adjust permissions or use agent enable --user root", account, job.Database.DefaultsFile)
				}
			}
			for _, root := range job.Roots {
				for _, flag := range []string{"-r", "-x"} {
					if err := exec.CommandContext(ctx, "runuser", "-u", account, "--", "/usr/bin/test", flag, root.Path).Run(); err != nil {
						return fmt.Errorf("%s cannot access backup source %s; adjust permissions or use agent enable --user root", account, root.Path)
					}
				}
			}
		}
	}
	return nil
}

func enableDaemon(ctx context.Context, configPath, account string, out io.Writer) error {
	if err := requireDaemonSystemd(); err != nil {
		return err
	}
	if account != "sovrel" && account != "root" {
		return errors.New("daemon account must be sovrel or root")
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if executable != "/usr/local/bin/sovrel" || filepath.Clean(configPath) != "/etc/sovrel/config.yaml" {
		return errors.New("daemon enable requires the standard Debian installation and /etc/sovrel/config.yaml")
	}
	c, activeConfig, err := agentEnableConfig(configPath)
	if err != nil {
		return err
	}
	if activeConfig != "" {
		if err := validateAgentTasks(c); err != nil {
			return err
		}
		if c.LocalVault == "" {
			return errors.New("initialize the repository before enabling the daemon")
		}
		if _, err := os.Stat(c.LocalVault); err != nil {
			return fmt.Errorf("initialize the repository before enabling the daemon: %w", err)
		}
		if err := checkAgentAccountAccess(ctx, c, activeConfig, account); err != nil {
			return err
		}
	}
	wasActive := exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", "sovrel-daemon.service").Run() == nil
	changed, err := installDaemonUnit(account)
	if err != nil {
		return err
	}
	if err := systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	if err := systemctl(ctx, "enable", "--now", "sovrel-daemon.service"); err != nil {
		return err
	}
	if changed && wasActive {
		if err := systemctl(ctx, "try-restart", "sovrel-daemon.service"); err != nil {
			return err
		}
	}
	if _, err := os.Stat("/etc/systemd/system/sovrel-backup.timer"); err == nil {
		if err := systemctl(ctx, "disable", "--now", "sovrel-backup.timer"); err != nil {
			return err
		}
	}
	if activeConfig == "" {
		fmt.Fprintf(out, "Sovrel agent enabled as %s. Waiting for a backup plan.\n", account)
	} else {
		fmt.Fprintf(out, "Sovrel agent enabled as %s: backup=%s, verify=%s, prune=%s.\n", account, backupScheduleLabel(c), maintenanceScheduleLabel(c.VerifyInterval), maintenanceScheduleLabel(c.PruneInterval))
	}
	return nil
}

func disableDaemon(ctx context.Context, out io.Writer) error {
	if err := requireDaemonSystemd(); err != nil {
		return err
	}
	if err := systemctl(ctx, "disable", "--now", "sovrel-daemon.service"); err != nil {
		return err
	}
	fmt.Fprintln(out, "Sovrel daemon disabled. Existing backups and configuration were kept.")
	return nil
}
