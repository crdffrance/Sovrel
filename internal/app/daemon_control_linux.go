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

//go:embed sovrel-dsm.service
var dsmDaemonUnit []byte

const (
	daemonUnitPath     = "/etc/systemd/system/sovrel-daemon.service"
	linuxSystemctlPath = "/usr/bin/systemctl"
	linuxRunuserPath   = "/usr/sbin/runuser"
)

func systemctl(ctx context.Context, args ...string) error {
	command := exec.CommandContext(ctx, linuxSystemctlPath, args...)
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

func linuxAgentUnit(account string) ([]byte, error) {
	switch account {
	case "root":
		return daemonUnit, nil
	case "sovrel":
		return bytes.Replace(daemonUnit, []byte("User=root\nGroup=root\n"), []byte("User=sovrel\nGroup=sovrel\n"), 1), nil
	default:
		return nil, errors.New("daemon account must be sovrel or root")
	}
}

// Before writing the unit, systemd reports the OLD account. Check that
// identity only for drop-ins that could override the new one. The effective
// identity is always checked again after daemon-reload. Ambiguous paths and
// unreadable files keep the conservative preflight check.
func agentIdentityOverride(paths []byte) bool {
	for _, path := range strings.Fields(string(paths)) {
		if !filepath.IsAbs(path) || strings.ContainsAny(path, `'"`) {
			return true
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return true
		}
		for _, line := range strings.Split(strings.TrimPrefix(string(body), "\uFEFF"), "\n") {
			key, _, ok := strings.Cut(line, "=")
			if ok {
				switch strings.TrimSpace(key) {
				case "User", "Group", "DynamicUser":
					return true
				}
			}
		}
	}
	return false
}

func checkLinuxAgentAccount(ctx context.Context, account string) error {
	return checkLinuxAgentAccountWithCommand(ctx, account, linuxSystemctlPath)
}

func checkLinuxAgentAccountWithCommand(ctx context.Context, account, command string) error {
	output, err := exec.CommandContext(ctx, command, "show", "--property=User", "--value", "sovrel-daemon.service").Output()
	if err != nil {
		return fmt.Errorf("check systemd agent account: %w", err)
	}
	effective := strings.TrimSpace(string(output))
	if effective == "" || effective == "0" {
		effective = "root"
	}
	if effective != account {
		return fmt.Errorf("systemd selects %s instead of %s. Review sovrel-daemon.service overrides with systemctl cat sovrel-daemon.service. No running job was stopped", effective, account)
	}
	return nil
}

func installDaemonUnit(account string) (bool, error) {
	unit, err := linuxAgentUnit(account)
	if err != nil {
		return false, err
	}
	return installManagedUnit(daemonUnitPath, unit)
}

func installManagedUnit(unitPath string, unit []byte) (bool, error) {
	if info, err := os.Lstat(unitPath); err == nil {
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("refusing non-regular systemd unit %s", unitPath)
		}
		current, err := os.ReadFile(unitPath)
		if err != nil {
			return false, err
		}
		if bytes.Equal(current, unit) {
			return false, nil
		}
		if !bytes.HasPrefix(current, []byte("# Managed by Sovrel.")) {
			return false, fmt.Errorf("existing %s was not installed by Sovrel", unitPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := writeManagedUnit(unitPath, unit); err != nil {
		return false, err
	}
	return true, nil
}

func writeDaemonUnit(unit []byte) error {
	return writeManagedUnit(daemonUnitPath, unit)
}

func writeManagedUnit(unitPath string, unit []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(unitPath), ".sovrel-daemon-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0644); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(unit); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), unitPath); err != nil {
		return err
	}
	return nil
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
		if err := exec.CommandContext(ctx, linuxRunuserPath, "-u", account, "--", "/usr/bin/test", item.flag, item.path).Run(); err != nil {
			return fmt.Errorf("%s cannot access %s (%s); adjust permissions or use agent enable --user root", account, item.description, item.path)
		}
	}
	if backupScheduleLabel(c) != "off" {
		for _, job := range c.Jobs {
			if job.Database != nil && job.Database.DefaultsFile != "" {
				if err := exec.CommandContext(ctx, linuxRunuserPath, "-u", account, "--", "/usr/bin/test", "-r", job.Database.DefaultsFile).Run(); err != nil {
					return fmt.Errorf("%s cannot read database credentials %s; adjust permissions or use agent enable --user root", account, job.Database.DefaultsFile)
				}
			}
			for _, root := range job.Roots {
				for _, flag := range []string{"-r", "-x"} {
					if err := exec.CommandContext(ctx, linuxRunuserPath, "-u", account, "--", "/usr/bin/test", flag, root.Path).Run(); err != nil {
						return fmt.Errorf("%s cannot access backup source %s; adjust permissions or use agent enable --user root", account, root.Path)
					}
				}
			}
		}
	}
	return nil
}

// The supervisor enumerates plans even when no secondary plan is enabled.
// Preflight as the service user, not as the administrator installing the unit.
func checkPlanDirectoryAccess(ctx context.Context, configPath, account string) error {
	dir := plansRoot(configPath)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for _, flag := range []string{"-r", "-x"} {
		if err := exec.CommandContext(ctx, linuxRunuserPath, "-u", account, "--", "/usr/bin/test", flag, dir).Run(); err != nil {
			return fmt.Errorf("%s cannot list backup plans (%s); check service permissions or preview sudo sovrel agent migrate", account, dir)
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
	dsm := executable == dsmCLI && filepath.Clean(configPath) == dsmConfig
	if dsm && account != "root" {
		return errors.New("the installed DSM agent requires root")
	}
	if !dsm && (executable != "/usr/local/bin/sovrel" || filepath.Clean(configPath) != "/etc/sovrel/config.yaml") {
		return errors.New("daemon enable requires the standard Debian installation and /etc/sovrel/config.yaml")
	}
	c, activeConfig, err := agentEnableConfig(configPath)
	if err != nil {
		return err
	}
	if account == "root" {
		if err := checkSystemAgentPlanAccess(configPath, ""); err != nil {
			return err
		}
		plans, err := ListPlans(configPath)
		if err != nil {
			return err
		}
		for _, plan := range plans {
			if err := checkSystemAgentPlanAccess(configPath, plan.Config); err != nil {
				return fmt.Errorf("cannot run plan %s as root: %w. For a legacy installation, preview sudo sovrel agent migrate", plan.Name, err)
			}
		}
	}
	if account != "root" {
		if err := checkPlanDirectoryAccess(ctx, configPath, account); err != nil {
			return err
		}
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
	if dsm {
		if err := checkRootControlledPath(dsmUnit, false); err != nil {
			return err
		}
		if _, err := installManagedUnit(dsmUnit, dsmDaemonUnit); err != nil {
			return err
		}
		if err := systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
		if err := systemctl(ctx, "enable", "--now", dsmService); err != nil {
			return err
		}
		fmt.Fprintln(out, "Sovrel DSM agent enabled at boot. Do not schedule a second backup task in DSM.")
		return nil
	}
	// A local drop-in may pin a different account. Check it before
	// changing the managed unit, so a failed migration leaves it intact.
	if _, err := os.Lstat(daemonUnitPath); err == nil {
		paths, err := exec.CommandContext(ctx, linuxSystemctlPath, "show", "--property=DropInPaths", "--value", "sovrel-daemon.service").Output()
		if err != nil {
			return fmt.Errorf("check systemd overrides: %w", err)
		}
		if agentIdentityOverride(paths) {
			if err := checkLinuxAgentAccount(ctx, account); err != nil {
				return err
			}
		}
	}
	wasActive := exec.CommandContext(ctx, linuxSystemctlPath, "is-active", "--quiet", "sovrel-daemon.service").Run() == nil
	changed, err := installDaemonUnit(account)
	if err != nil {
		return err
	}
	if err := systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	if err := checkLinuxAgentAccount(ctx, account); err != nil {
		return err
	}
	if err := systemctl(ctx, "enable", "--now", "sovrel-daemon.service"); err != nil {
		return err
	}
	if _, err := os.Stat("/etc/systemd/system/sovrel-backup.timer"); err == nil {
		if err := systemctl(ctx, "disable", "--now", "sovrel-backup.timer"); err != nil {
			return err
		}
	}
	if changed && wasActive {
		// Never send SIGTERM to a worker while it may be uploading a snapshot.
		fmt.Fprintf(out, "Sovrel agent configured as %s for its next start. Running operations were left intact.\n", account)
		return nil
	}
	if activeConfig == "" {
		fmt.Fprintf(out, "Sovrel agent enabled as %s. Waiting for a backup plan.\n", account)
	} else {
		fmt.Fprintf(out, "Sovrel agent enabled as %s: backup=%s, verify=%s, prune=%s.\n", account, backupScheduleLabel(c), maintenanceScheduleLabel(c.VerifyInterval), maintenanceScheduleLabel(c.PruneInterval))
	}
	return nil
}

func disableDaemon(ctx context.Context, configPath string, out io.Writer) error {
	if err := requireDaemonSystemd(); err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	service := "sovrel-daemon.service"
	if executable == dsmCLI || filepath.Clean(configPath) == dsmConfig {
		if executable != dsmCLI || filepath.Clean(configPath) != dsmConfig {
			return errors.New("use the installed DSM CLI and its standard config to disable the DSM agent")
		}
		service = dsmService
	}
	if err := systemctl(ctx, "disable", "--now", service); err != nil {
		return err
	}
	fmt.Fprintln(out, "Sovrel daemon disabled. Existing backups and configuration were kept.")
	return nil
}
