package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type DesktopUpdateStatus struct {
	Request string    `json:"request,omitempty"`
	State   string    `json:"state"`
	Version string    `json:"version,omitempty"`
	Message string    `json:"message"`
	Time    time.Time `json:"time"`
}

func desktopStatusPath(cli string) string { return cli + ".update-status.json" }

func ReadDesktopUpdateStatus(cli string) (DesktopUpdateStatus, error) {
	data, err := os.ReadFile(desktopStatusPath(cli))
	if errors.Is(err, os.ErrNotExist) {
		return DesktopUpdateStatus{}, nil
	}
	if err != nil {
		return DesktopUpdateStatus{}, err
	}
	var status DesktopUpdateStatus
	if err := json.Unmarshal(data, &status); err != nil {
		return DesktopUpdateStatus{}, err
	}
	return status, nil
}

func writeDesktopUpdateStatus(cli string, status DesktopUpdateStatus) error {
	data, err := json.Marshal(status)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(cli), ".sovrel-update-status-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0644); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), desktopStatusPath(cli))
}

func desktopWorkerPath(target string) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(target), ".sovrel-updater-*")
	if err != nil {
		return "", err
	}
	name := file.Name()
	if runtime.GOOS == "windows" {
		// Windows requires an .exe suffix to launch the protected helper copy.
		if err := file.Close(); err != nil {
			_ = os.Remove(name)
			return "", err
		}
		if err := os.Rename(name, name+".exe"); err != nil {
			_ = os.Remove(name)
			return "", err
		}
		name += ".exe"
		file, err = os.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			_ = os.Remove(name)
			return "", err
		}
	}
	remove := true
	defer func() {
		_ = file.Close()
		if remove {
			_ = os.Remove(name)
		}
	}()
	input, err := os.Open(target)
	if err != nil {
		return "", err
	}
	defer input.Close()
	n, err := io.Copy(file, io.LimitReader(input, maxBinary+1))
	if err != nil || n <= 0 || n > maxBinary {
		return "", errors.New("could not copy installed CLI into update helper")
	}
	if err := file.Chmod(0755); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	remove = false
	return name, nil
}

// StartDesktopWorker runs a protected copy of the installed CLI after this
// process exits, so Windows can replace both original executables.
func StartDesktopWorker(ctx context.Context, rollback bool, guiPID int, channel, request string) error {
	if err := requireDesktopElevation(); err != nil {
		return err
	}
	targets, err := InstalledDesktopTargets()
	if err != nil {
		return err
	}
	if err := requireTrustedDesktopTargets(targets); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(self), filepath.Clean(targets.CLI)) {
		return errors.New("start desktop updates from the installed Sovrel CLI")
	}
	if err := regularFile(targets.CLI); err != nil {
		return err
	}
	if err := regularFile(targets.GUI); err != nil {
		return err
	}
	worker, err := desktopWorkerPath(targets.CLI)
	if err != nil {
		return err
	}
	args := []string{"update", "--desktop-worker", "--wait-pid", fmt.Sprint(guiPID), "--channel", channel}
	if request != "" {
		args = append(args, "--desktop-request", request)
	}
	if rollback {
		args = append(args, "--rollback")
	}
	command := exec.Command(worker, args...)
	hideUpdateConsole(command)
	logFile, err := os.OpenFile(targets.CLI+".update.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		_ = os.Remove(worker)
		return err
	}
	defer logFile.Close()
	command.Stdout, command.Stderr = logFile, logFile
	if err := command.Start(); err != nil {
		_ = os.Remove(worker)
		return err
	}
	_ = command.Process.Release()
	return nil
}

// RunDesktopWorker is invoked only by the protected helper copy.
func RunDesktopWorker(ctx context.Context, rollback bool, guiPID int, currentVersion, channel, request string, out io.Writer) (err error) {
	if err := requireDesktopElevation(); err != nil {
		return err
	}
	targets, err := InstalledDesktopTargets()
	if err != nil {
		return err
	}
	if err := requireTrustedDesktopTargets(targets); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(filepath.Dir(self)), filepath.Clean(filepath.Dir(targets.CLI))) || !strings.HasPrefix(filepath.Base(self), ".sovrel-updater-") {
		return errors.New("desktop update worker must run from the protected installation directory")
	}
	defer cleanupDesktopWorker(self)
	lock, err := lockUpdate(targets.CLI)
	if err != nil {
		return err
	}
	defer unlockUpdate(lock)
	report := func(state, message string) error {
		return writeDesktopUpdateStatus(targets.CLI, DesktopUpdateStatus{
			Request: request, State: state, Version: currentVersion, Message: message, Time: time.Now().UTC(),
		})
	}
	defer func() {
		message := "Sovrel was updated to " + currentVersion + "."
		if rollback {
			message = "Sovrel was restored to " + currentVersion + "."
		}
		state := "complete"
		if err != nil {
			state, message = "failed", err.Error()
		}
		if statusErr := report(state, message); statusErr != nil {
			fmt.Fprintf(out, "Could not save update status: %v\n", statusErr)
		}
	}()
	if err := report("running", "Preparing the signed desktop update."); err != nil {
		return err
	}
	beforeSwap := func() error {
		if guiPID == 0 {
			return nil
		}
		if err := report("ready", "Verified files are ready. Sovrel will restart to finish installation."); err != nil {
			return err
		}
		return waitForDesktopProcess(ctx, guiPID)
	}
	if rollback {
		version, rollbackErr := rollbackDesktopPair(ctx, targets, beforeSwap)
		if rollbackErr != nil {
			return rollbackErr
		}
		currentVersion = version
		fmt.Fprintf(out, "Restored Sovrel %s desktop CLI and GUI.\n", version)
		return nil
	}
	client := NewClient()
	candidate, err := client.CheckForPlatformChannel(ctx, currentVersion, runtime.GOOS, runtime.GOARCH, channel)
	if err != nil {
		return err
	}
	if candidate == nil {
		return errors.New("no newer desktop release is available on the selected channel")
	}
	if err := client.applyDesktopPair(ctx, candidate, targets, beforeSwap); err != nil {
		return err
	}
	currentVersion = candidate.Tag
	fmt.Fprintf(out, "Installed Sovrel %s desktop CLI and GUI.\n", candidate.Tag)
	return nil
}
