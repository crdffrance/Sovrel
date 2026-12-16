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
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/update"
)

const windowsAgentTask = `\SovrelAgent`

func windowsAgentTaskFile() (string, error) {
	windowsDir, err := windows.KnownFolderPath(windows.FOLDERID_Windows, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", err
	}
	return filepath.Join(windowsDir, "System32", "Tasks", "SovrelAgent"), nil
}

func trustedExistingWindowsAgentTask() (bool, error) {
	path, err := windowsAgentTaskFile()
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := checkWindowsProgramPath(path, false); err != nil {
		return false, fmt.Errorf("refusing pre-existing user-controlled SovrelAgent task: %w", err)
	}
	return true, nil
}

func taskXMLValue(value string) string {
	var out bytes.Buffer
	_ = xml.EscapeText(&out, []byte(value))
	return out.String()
}

func runSchtasks(ctx context.Context, args ...string) (string, error) {
	systemDir, err := windows.KnownFolderPath(windows.FOLDERID_System, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", err
	}
	command := exec.CommandContext(ctx, filepath.Join(systemDir, "schtasks.exe"), args...)
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	output, err := command.CombinedOutput()
	result := strings.TrimSpace(string(output))
	if err != nil {
		return "", fmt.Errorf("schtasks %s: %s: %w", strings.Join(args, " "), result, err)
	}
	return result, nil
}

func schtasks(ctx context.Context, args ...string) error {
	_, err := runSchtasks(ctx, args...)
	return err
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
	self, err := os.Executable()
	if err != nil {
		return err
	}
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(self), targets.CLI) {
		return errors.New("enable the Windows agent from the installed Sovrel CLI")
	}
	if err := checkWindowsAgentProfile(configPath, ""); err != nil {
		return err
	}
	plans, err := ListPlans(configPath)
	if err != nil {
		return err
	}
	for _, plan := range plans {
		if err := checkWindowsAgentProfile(configPath, plan.Config); err != nil {
			return err
		}
	}
	if err := checkWindowsAgentReboot(true); err != nil {
		return err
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
		if info, err := os.Stat(c.CacheDir); err == nil && !info.IsDir() {
			return errors.New("the agent cache path is not a directory")
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read the agent cache directory: %w", err)
		}
	}
	if strings.ContainsAny(layout.bin+configPath, `"`) {
		return errors.New("installed paths cannot contain quotes")
	}
	data := []byte(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
<RegistrationInfo><Description>Sovrel scheduled backup, verification and retention agent</Description><SecurityDescriptor>D:P(A;;FA;;;SY)(A;;FA;;;BA)</SecurityDescriptor></RegistrationInfo>
<Triggers><BootTrigger><Enabled>true</Enabled></BootTrigger></Triggers>
<Principals><Principal id="Author"><UserId>S-1-5-18</UserId><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
<Settings><Enabled>false</Enabled><MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy><DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries><StopIfGoingOnBatteries>false</StopIfGoingOnBatteries><AllowStartOnDemand>true</AllowStartOnDemand><StartWhenAvailable>true</StartWhenAvailable><RunOnlyIfIdle>false</RunOnlyIfIdle><RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable><ExecutionTimeLimit>PT0S</ExecutionTimeLimit><RestartOnFailure><Interval>PT1M</Interval><Count>10</Count></RestartOnFailure></Settings>
<Actions Context="Author"><Exec><Command>` + taskXMLValue(layout.bin) + `</Command><Arguments>--config "` + taskXMLValue(configPath) + `" agent run --all</Arguments></Exec></Actions></Task>`)
	file, err := os.CreateTemp(filepath.Dir(layout.bin), ".sovrel-agent-*.xml")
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
	replace, err := trustedExistingWindowsAgentTask()
	if err != nil {
		return err
	}
	args := []string{"/Create", "/TN", windowsAgentTask, "/XML", file.Name()}
	if replace {
		args = append(args, "/F")
	}
	if err := schtasks(ctx, args...); err != nil {
		return err
	}
	if registered, trustErr := trustedExistingWindowsAgentTask(); trustErr != nil || !registered {
		removeErr := schtasks(ctx, "/Delete", "/TN", windowsAgentTask, "/F")
		if trustErr == nil {
			trustErr = errors.New("SovrelAgent task disappeared after registration")
		}
		return errors.Join(trustErr, removeErr)
	}
	if err := schtasks(ctx, "/Change", "/TN", windowsAgentTask, "/ENABLE"); err != nil {
		_ = schtasks(ctx, "/Delete", "/TN", windowsAgentTask, "/F")
		return err
	}
	requested := time.Now()
	if err := schtasks(ctx, "/Run", "/TN", windowsAgentTask); err != nil {
		return err
	}
	if activeConfig == "" {
		fmt.Fprintln(out, "Sovrel agent enabled with Task Scheduler. Waiting for a backup plan.")
		return nil
	}
	if err := waitForWindowsAgent(ctx, activeConfig, c.CacheDir, requested); err != nil {
		return err
	}
	fmt.Fprintln(out, "Sovrel agent enabled and started with Task Scheduler.")
	return nil
}

func waitForWindowsAgent(parent context.Context, configPath, cacheDir string, requested time.Time) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		if detail := readWindowsAgentFailure(configPath, requested); detail != "" {
			return fmt.Errorf("Windows background agent stopped: %s", detail)
		}
		running, err := daemonRunning(cacheDir)
		if err != nil {
			return fmt.Errorf("read Windows agent status: %w", err)
		}
		if running {
			state, err := readDaemonState(cacheDir)
			if err != nil {
				return fmt.Errorf("read Windows agent status: %w", err)
			}
			if state.PID != 0 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			if err := parent.Err(); err != nil {
				return err
			}
			query, done := context.WithTimeout(parent, 3*time.Second)
			status, err := runSchtasks(query, "/Query", "/TN", windowsAgentTask, "/FO", "LIST")
			done()
			message := errors.New("Sovrel is waiting for Windows Task Scheduler to start the background agent")
			if err == nil && status != "" {
				message = fmt.Errorf("%w. Task Scheduler status: %s", message, strings.Join(strings.Fields(status), " "))
			}
			recordWindowsAgentFailure(configPath, message)
			return message
		case <-tick.C:
		}
	}
}

// A failed /Query /TN is ambiguous on localized versions of Windows.
// Require both the absence of the task file and a successful enumeration
// before treating a repeated disable as a no-op.
func windowsAgentAbsent(ctx context.Context) (bool, error) {
	file, err := windowsAgentTaskFile()
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	list, err := runSchtasks(ctx, "/Query", "/FO", "CSV", "/NH")
	if err != nil {
		return false, err
	}
	return agentAbsentFromList(list)
}

func agentAbsentFromList(list string) (bool, error) {
	seenTask := false
	for _, line := range strings.Split(list, "\n") {
		name, _, ok := strings.Cut(strings.TrimSpace(line), `",`)
		if !ok || !strings.HasPrefix(name, `"\`) {
			continue
		}
		seenTask = true
		if strings.EqualFold(name[1:], windowsAgentTask) {
			return false, nil
		}
	}
	if !seenTask {
		return false, errors.New("could not confirm Windows Task Scheduler state")
	}
	return true, nil
}

func disableDaemon(ctx context.Context, configPath string, out io.Writer) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("disable the Windows agent from an elevated terminal")
	}
	plans, err := ListPlans(configPath)
	if err != nil {
		return err
	}
	for _, plan := range plans {
		c, err := readConfig(plan.Config)
		if err != nil {
			continue
		}
		running, err := daemonRunning(c.CacheDir)
		if err != nil {
			return err
		}
		if running {
			state, err := readDaemonState(c.CacheDir)
			if err != nil {
				return err
			}
			if state.Running != "" {
				return fmt.Errorf("plan %s is %s; wait until it finishes before disabling the agent", plan.Name, state.Running)
			}
		}
	}
	if absent, err := windowsAgentAbsent(ctx); err != nil {
		return err
	} else if absent {
		fmt.Fprintln(out, "Sovrel agent is already disabled.")
		return nil
	}
	// An idle or queued task cannot be ended, but still needs to be removed.
	_ = schtasks(ctx, "/End", "/TN", windowsAgentTask)
	if err := schtasks(ctx, "/Delete", "/TN", windowsAgentTask, "/F"); err != nil {
		return err
	}
	fmt.Fprintln(out, "Sovrel agent disabled.")
	return nil
}
