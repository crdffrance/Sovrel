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
	"path/filepath"
	"strings"

	"sovrel.local/sovrel/internal/privatefile"
)

const macAgentLabel = "com.sovrel.agent"
const macAgentPlist = "/Library/LaunchDaemons/com.sovrel.agent.plist"

func xmlValue(value string) string {
	var out bytes.Buffer
	_ = xml.EscapeText(&out, []byte(value))
	return out.String()
}

func launchctl(ctx context.Context, args ...string) error {
	command := exec.CommandContext(ctx, "launchctl", args...)
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(string(output)), err)
	}
	return nil
}

func enableDaemon(ctx context.Context, configPath, account string, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("enable the macOS agent as root")
	}
	if account != "sovrel" && account != "root" {
		return errors.New("macOS agent runs as root")
	}
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	if filepath.Clean(configPath) != layout.config {
		return errors.New("agent enable requires the installed configuration")
	}
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if err := validateAgentTasks(c); err != nil {
		return err
	}
	if _, err := os.Stat(c.LocalVault); err != nil {
		return fmt.Errorf("initialize the repository first: %w", err)
	}
	logDir := "/Library/Logs/Sovrel"
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return err
	}
	if err := privatefile.Restrict(logDir, 0700); err != nil {
		return err
	}
	data := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>` + macAgentLabel + `</string>
<key>ProgramArguments</key><array><string>` + xmlValue(layout.bin) + `</string><string>--config</string><string>` + xmlValue(configPath) + `</string><string>agent</string><string>run</string><string>--all</string></array>
<key>UserName</key><string>root</string><key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
<key>StandardOutPath</key><string>` + logDir + `/agent.log</string>
<key>StandardErrorPath</key><string>` + logDir + `/agent-error.log</string>
</dict></plist>`)
	if existing, err := os.ReadFile(macAgentPlist); err == nil {
		if !bytes.Contains(existing, []byte("<string>"+macAgentLabel+"</string>")) {
			return errors.New("existing launchd service is not managed by Sovrel")
		}
		_ = launchctl(ctx, "bootout", "system/"+macAgentLabel)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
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
	if err := os.Rename(file.Name(), macAgentPlist); err != nil {
		return err
	}
	if err := launchctl(ctx, "bootstrap", "system", macAgentPlist); err != nil {
		return err
	}
	fmt.Fprintln(out, "Sovrel agent enabled and started with launchd.")
	return nil
}

func disableDaemon(ctx context.Context, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("disable the macOS agent as root")
	}
	if err := launchctl(ctx, "bootout", "system/"+macAgentLabel); err != nil {
		return err
	}
	if err := os.Remove(macAgentPlist); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fmt.Fprintln(out, "Sovrel agent disabled.")
	return nil
}
