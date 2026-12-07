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
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if len(c.Jobs) == 0 {
		return errors.New("configure at least one backup before enabling the daemon")
	}
	if c.LocalVault == "" {
		return errors.New("initialize the repository before enabling the daemon")
	}
	if _, err := os.Stat(c.LocalVault); err != nil {
		return fmt.Errorf("initialize the repository before enabling the daemon: %w", err)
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
	fmt.Fprintf(out, "Sovrel daemon enabled as %s. It runs configured backups daily at backup_time.\n", account)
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
