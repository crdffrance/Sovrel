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

const macAgentLabel = "com.sovrel.agent"
const macAgentPlist = "/Library/LaunchDaemons/com.sovrel.agent.plist"
const macAgentService = "system/" + macAgentLabel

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

func bootstrapMacAgent(ctx context.Context) error {
	for attempt := 0; ; attempt++ {
		err := launchctl(ctx, "bootstrap", "system", macAgentPlist)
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

func enableDaemon(ctx context.Context, configPath, account string, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("enable the macOS agent as root")
	}
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	if filepath.Clean(configPath) != layout.config {
		return errors.New("agent enable requires the installed configuration")
	}
	desktopAccount, uid, err := macAgentAccount(layout.admin)
	if err != nil {
		return err
	}
	if account != "sovrel" && account != desktopAccount {
		return fmt.Errorf("the macOS agent runs as the Sovrel desktop account (%s)", desktopAccount)
	}
	c, activeConfig, err := agentEnableConfig(configPath)
	if err != nil {
		return err
	}
	if activeConfig != "" {
		if err := validateAgentTasks(c); err != nil {
			return err
		}
		if _, err := os.Stat(c.LocalVault); err != nil {
			return fmt.Errorf("initialize the repository first: %w", err)
		}
	}
	logDir := "/Library/Logs/Sovrel"
	if err := prepareMacAgentLogs(logDir, uid); err != nil {
		return err
	}
	data := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>` + macAgentLabel + `</string>
<key>ProgramArguments</key><array><string>/usr/local/bin/sovrel</string><string>--config</string><string>` + xmlValue(layout.config) + `</string><string>agent</string><string>run</string><string>--all</string></array>
<key>UserName</key><string>` + xmlValue(desktopAccount) + `</string><key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>ExitTimeOut</key><integer>180</integer>
<key>StandardOutPath</key><string>` + logDir + `/desktop-agent.log</string>
<key>StandardErrorPath</key><string>` + logDir + `/desktop-agent-error.log</string>
</dict></plist>`)
	existing, err := os.ReadFile(macAgentPlist)
	if err == nil {
		if !bytes.Contains(existing, []byte("<string>"+macAgentLabel+"</string>")) {
			return errors.New("existing launchd service is not managed by Sovrel")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if bytes.Equal(existing, data) {
		if launchctl(ctx, "print", macAgentService) == nil {
			fmt.Fprintln(out, "Sovrel agent is already enabled.")
			return nil
		}
		if err := bootstrapMacAgent(ctx); err != nil {
			return err
		}
		fmt.Fprintln(out, "Sovrel agent started with launchd.")
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(macAgentPlist), ".sovrel-agent-*.plist")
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
	if launchctl(ctx, "print", macAgentService) == nil {
		if err := launchctl(ctx, "bootout", macAgentService); err != nil {
			return err
		}
	}
	if err := os.Rename(file.Name(), macAgentPlist); err != nil {
		return err
	}
	if err := bootstrapMacAgent(ctx); err != nil {
		return err
	}
	fmt.Fprintln(out, "Sovrel agent enabled and started with launchd.")
	return nil
}

func disableDaemon(ctx context.Context, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("disable the macOS agent as root")
	}
	if launchctl(ctx, "print", macAgentService) == nil {
		if err := launchctl(ctx, "bootout", macAgentService); err != nil {
			return err
		}
	}
	if err := os.Remove(macAgentPlist); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fmt.Fprintln(out, "Sovrel agent disabled.")
	return nil
}
