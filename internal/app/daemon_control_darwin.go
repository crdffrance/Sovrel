//go:build darwin

package app

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type macRegistration struct {
	label, config, account, logName string
}

func (r macRegistration) plist() string   { return "/Library/LaunchDaemons/" + r.label + ".plist" }
func (r macRegistration) service() string { return "system/" + r.label }

func macRegistrationFor(path string) (macRegistration, error) {
	switch filepath.Clean(path) {
	case macSystemConfig:
		return macRegistration{"com.sovrel.system-agent", macSystemConfig, "root", "agent"}, nil
	case macDesktopConfig:
		return macRegistration{"com.sovrel.agent", macDesktopConfig, "", "desktop-agent"}, nil
	default:
		return macRegistration{}, errors.New("agent management requires an installed Sovrel profile")
	}
}

// A persistent root service may only execute a binary on a trusted path.
func checkMacRootPath(path string, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 ||
		(directory && !info.IsDir()) || (!directory && (!info.Mode().IsRegular() || info.Mode().Perm()&0100 == 0)) {
		return fmt.Errorf("system agent requires a root-owned path writable only by root: %s", path)
	}
	acl, err := macRootPathHasExtendedACL(path)
	if err != nil {
		return err
	}
	if acl {
		return fmt.Errorf("system agent refuses an extended ACL on %s", path)
	}
	return nil
}

func xmlValue(value string) string {
	var out bytes.Buffer
	_ = xml.EscapeText(&out, []byte(value))
	return out.String()
}

func launchctl(ctx context.Context, args ...string) error {
	command := exec.CommandContext(ctx, "/bin/launchctl", args...)
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(string(output)), err)
	}
	return nil
}

// The desktop account owns the installation state and local backup objects.
// Only service registration requires elevation.
func macAgentAccount(admin string) (string, int, error) {
	info, err := os.Lstat(admin)
	if err != nil {
		return "", 0, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || owner.Uid == 0 {
		return "", 0, errors.New("Sovrel's installation directory must belong to the desktop account")
	}
	account, err := user.LookupId(strconv.FormatUint(uint64(owner.Uid), 10))
	if err != nil {
		return "", 0, fmt.Errorf("find the Sovrel desktop account: %w", err)
	}
	return account.Username, int(owner.Uid), nil
}

func prepareMacAgentLogs(dir string, uid int) error {
	if err := os.Mkdir(dir, 0711); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("the agent log directory %s must be owned and writable only by root", dir)
	}
	// launchd may have created legacy logs readable only because this
	// directory was private. Restrict those files before opening traversal.
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	for _, name := range []string{"agent.log", "agent-error.log"} {
		if err := prepareMacAgentLog(filepath.Join(dir, name), 0, false); err != nil {
			return err
		}
	}
	for _, name := range []string{"desktop-agent.log", "desktop-agent-error.log"} {
		if err := prepareMacAgentLog(filepath.Join(dir, name), uid, true); err != nil {
			return err
		}
	}
	return os.Chmod(dir, 0711)
}

func prepareMacAgentLog(path string, uid int, create bool) error {
	flags := os.O_WRONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if create {
		flags |= os.O_CREATE
	}
	file, err := os.OpenFile(path, flags, 0600)
	if !create && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Nlink != 1 {
		return fmt.Errorf("refusing a non-regular or linked agent log: %s", path)
	}
	if err := file.Chmod(0600); err != nil {
		return err
	}
	return file.Chown(uid, -1)
}

func bootstrapMacAgent(ctx context.Context, plist string) error {
	for attempt := 0; ; attempt++ {
		err := launchctl(ctx, "bootstrap", "system", plist)
		if err == nil || attempt == 9 || ctx.Err() != nil {
			return err
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (r macRegistration) data(logDir string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>` + r.label + `</string>
<key>ProgramArguments</key><array><string>` + xmlValue(macProtectedCLI) + `</string><string>--config</string><string>` + xmlValue(r.config) + `</string><string>agent</string><string>run</string><string>--all</string></array>
<key>UserName</key><string>` + xmlValue(r.account) + `</string><key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>ExitTimeOut</key><integer>180</integer>
<key>StandardOutPath</key><string>` + logDir + "/" + r.logName + `.log</string>
<key>StandardErrorPath</key><string>` + logDir + "/" + r.logName + `-error.log</string>
</dict></plist>`)
}

func enableDaemon(ctx context.Context, configPath, account string, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("enable the macOS agent as root")
	}
	r, err := macRegistrationFor(configPath)
	if err != nil {
		return err
	}
	logDir := "/Library/Logs/Sovrel"
	if r.config == macSystemConfig {
		if account != "root" {
			return errors.New("the macOS system profile requires root")
		}
		for _, path := range []string{"/Library", "/Library/Application Support", macProtectedRoot, macProtectedRoot + "/bin", macProtectedCLI} {
			if err := checkMacRootPath(path, path != macProtectedCLI); err != nil {
				return err
			}
		}
		if err := os.Mkdir(macSystemAdmin, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := checkMacRootPath(macSystemAdmin, true); err != nil {
			return err
		}
		if err := os.Chmod(macSystemAdmin, 0700); err != nil {
			return err
		}
		if err := os.Mkdir(logDir, 0711); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := checkMacRootPath(logDir, true); err != nil {
			return err
		}
		for _, name := range []string{"agent.log", "agent-error.log"} {
			if err := prepareMacAgentLog(filepath.Join(logDir, name), 0, true); err != nil {
				return err
			}
		}
	} else {
		desktop, uid, err := macAgentAccount(macDesktopAdmin)
		if err != nil {
			return err
		}
		if account != "sovrel" && account != desktop {
			return errors.New("desktop plans belong to the desktop account. Use sudo sovrel setup for system backups")
		}
		r.account = desktop
		if err := prepareMacAgentLogs(logDir, uid); err != nil {
			return err
		}
	}
	// Each service reads its own plans at runtime under its own identity.
	data := r.data(logDir)
	existing, err := os.ReadFile(r.plist())
	if err == nil {
		if !bytes.Contains(existing, []byte("<string>"+r.label+"</string>")) {
			return errors.New("existing launchd service is not managed by Sovrel")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	job, err := r.inspect(ctx)
	if err != nil {
		return err
	}
	if bytes.Equal(existing, data) && job != macSpawnFailed {
		if job == macAbsent {
			if err := bootstrapMacAgent(ctx, r.plist()); err != nil {
				return err
			}
		}
		if err := r.waitRunning(ctx); err != nil {
			return err
		}
		fmt.Fprintln(out, "Sovrel agent is running with launchd.")
		return nil
	}
	if job != macAbsent && !r.canReload(existing, data, job) {
		return errors.New("the previous macOS agent may still be active. Wait for operations to finish before restarting the agent")
	}
	file, err := os.CreateTemp(filepath.Dir(r.plist()), ".sovrel-agent-*.plist")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0644); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if job == macSpawnFailed {
		// KeepAlive can retry while the new plist is being staged.
		current, err := r.inspect(ctx)
		if err != nil {
			return err
		}
		if !r.canReload(existing, data, current) {
			return errors.New("macOS agent state changed during repair. Try again after the current operation finishes")
		}
		if err := launchctl(ctx, "bootout", r.service()); err != nil {
			return err
		}
	}
	if err := os.Rename(file.Name(), r.plist()); err != nil {
		return err
	}
	if err := bootstrapMacAgent(ctx, r.plist()); err != nil {
		return err
	}
	if err := r.waitRunning(ctx); err != nil {
		return err
	}
	fmt.Fprintf(out, "Sovrel agent enabled and started as %s with launchd.\n", r.account)
	return nil
}

func disableDaemon(ctx context.Context, configPath string, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("disable the macOS agent as root")
	}
	r, err := macRegistrationFor(configPath)
	if err != nil {
		return err
	}
	if launchctl(ctx, "print", r.service()) == nil {
		if err := launchctl(ctx, "bootout", r.service()); err != nil {
			return err
		}
	}
	if err := os.Remove(r.plist()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fmt.Fprintln(out, "Sovrel agent disabled.")
	return nil
}
