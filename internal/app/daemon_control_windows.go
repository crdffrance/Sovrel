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
	"syscall"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

const windowsAgentTask = `\SovrelAgent`

func taskXMLValue(value string) string {
	var out bytes.Buffer
	_ = xml.EscapeText(&out, []byte(value))
	return out.String()
}

func schtasks(ctx context.Context, args ...string) error {
	command := exec.CommandContext(ctx, "schtasks.exe", args...)
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("schtasks %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(string(output)), err)
	}
	return nil
}

func enableDaemon(ctx context.Context, configPath, account string, out io.Writer) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("enable the Windows agent from an elevated terminal")
	}
	if account != "sovrel" && account != "root" {
		return errors.New("Windows agent runs as LocalSystem")
	}
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(configPath), layout.config) {
		return errors.New("agent enable requires the installed configuration")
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
	if strings.ContainsAny(layout.bin+configPath, `"`) {
		return errors.New("installed paths cannot contain quotes")
	}
	data := []byte(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
<RegistrationInfo><Description>Sovrel scheduled backup, verification and retention agent</Description></RegistrationInfo>
<Triggers><BootTrigger><Enabled>true</Enabled></BootTrigger></Triggers>
<Principals><Principal id="Author"><UserId>S-1-5-18</UserId><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
<Settings><MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy><DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries><StopIfGoingOnBatteries>false</StopIfGoingOnBatteries><StartWhenAvailable>true</StartWhenAvailable><ExecutionTimeLimit>PT0S</ExecutionTimeLimit><RestartOnFailure><Interval>PT1M</Interval><Count>10</Count></RestartOnFailure></Settings>
<Actions Context="Author"><Exec><Command>` + taskXMLValue(layout.bin) + `</Command><Arguments>--config "` + taskXMLValue(configPath) + `" agent run --all</Arguments></Exec></Actions></Task>`)
	file, err := os.CreateTemp(layout.admin, ".sovrel-agent-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	// schtasks accepts XML content in the system's active encoding when loaded
	// from a file, so emit UTF-16LE with a BOM as declared above.
	units := utf16.Encode([]rune(string(data)))
	encoded := make([]byte, 2, 2+len(units)*2)
	encoded[0], encoded[1] = 0xff, 0xfe
	for _, unit := range units {
		encoded = append(encoded, byte(unit), byte(unit>>8))
	}
	if _, err := file.Write(encoded); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := schtasks(ctx, "/Create", "/TN", windowsAgentTask, "/XML", file.Name(), "/F"); err != nil {
		return err
	}
	if err := schtasks(ctx, "/Run", "/TN", windowsAgentTask); err != nil {
		return err
	}
	fmt.Fprintln(out, "Sovrel agent enabled and started with Task Scheduler.")
	return nil
}

func disableDaemon(ctx context.Context, out io.Writer) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("disable the Windows agent from an elevated terminal")
	}
	if err := schtasks(ctx, "/End", "/TN", windowsAgentTask); err != nil {
		return err
	}
	if err := schtasks(ctx, "/Delete", "/TN", windowsAgentTask, "/F"); err != nil {
		return err
	}
	fmt.Fprintln(out, "Sovrel agent disabled.")
	return nil
}
