//go:build windows

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/model"
)

var shadowIDPattern = regexp.MustCompile(`^\{[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\}$`)
var shadowDevicePattern = regexp.MustCompile(`(?i)^\\\\\?\\GLOBALROOT\\Device\\HarddiskVolumeShadowCopy[0-9]+$`)

const createShadowScript = `$ErrorActionPreference='Stop'
$ProgressPreference='SilentlyContinue'
$created=$null
try {
  $created=Invoke-CimMethod -ClassName Win32_ShadowCopy -MethodName Create -Arguments @{Volume=$env:SOVREL_VSS_VOLUME;Context='ClientAccessible'}
  if ($created.ReturnValue -ne 0 -or -not $created.ShadowID) { throw "VSS returned $($created.ReturnValue)" }
  $copy=Get-CimInstance -ClassName Win32_ShadowCopy -Filter ("ID='"+$created.ShadowID+"'")
  if (-not $copy.DeviceObject) { throw 'VSS did not expose a shadow device' }
  @{id=$created.ShadowID;device=$copy.DeviceObject} | ConvertTo-Json -Compress
} catch {
  if ($created -and $created.ShadowID) {
    Get-CimInstance -ClassName Win32_ShadowCopy -Filter ("ID='"+$created.ShadowID+"'") -ErrorAction SilentlyContinue | Remove-CimInstance -ErrorAction SilentlyContinue
  }
  throw
}`

const removeShadowScript = `$ErrorActionPreference='Stop'
$copy=Get-CimInstance -ClassName Win32_ShadowCopy -Filter ("ID='"+$env:SOVREL_VSS_ID+"'")
if (-not $copy) { throw 'VSS snapshot was not found for cleanup' }
$copy | Remove-CimInstance -ErrorAction Stop`

type shadowCopy struct {
	ID     string `json:"id"`
	Device string `json:"device"`
}

func vssCommand(ctx context.Context, script, variable, value string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Env = append(os.Environ(), variable+"="+value)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("VSS command: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return output, nil
}

func createShadow(ctx context.Context, volume string) (shadowCopy, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var output []byte
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		output, err = vssCommand(ctx, createShadowScript, "SOVREL_VSS_VOLUME", volume+`\`)
		if err == nil || !strings.Contains(err.Error(), "VSS returned 9") || attempt == 4 {
			break
		}
		pause := time.Duration(1<<attempt) * time.Second
		select {
		case <-ctx.Done():
			return shadowCopy{}, ctx.Err()
		case <-time.After(pause):
		}
	}
	if err != nil {
		return shadowCopy{}, err
	}
	var copy shadowCopy
	if err := json.Unmarshal(output, &copy); err != nil || !shadowIDPattern.MatchString(copy.ID) {
		return shadowCopy{}, errors.New("VSS returned an invalid snapshot identifier or device")
	}
	if !shadowDevicePattern.MatchString(copy.Device) {
		return shadowCopy{}, errors.Join(errors.New("VSS returned an invalid shadow device"), removeShadow(copy.ID))
	}
	return copy, nil
}

func removeShadow(id string) error {
	if !shadowIDPattern.MatchString(id) {
		return errors.New("invalid VSS snapshot identifier")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	_, err := vssCommand(ctx, removeShadowScript, "SOVREL_VSS_ID", id)
	return err
}

func vssVolume(path string) (string, string, error) {
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	if len(volume) != 2 || volume[1] != ':' || !((volume[0] >= 'A' && volume[0] <= 'Z') || (volume[0] >= 'a' && volume[0] <= 'z')) {
		return "", "", fmt.Errorf("VSS needs a local drive-letter source: %s", path)
	}
	rel, err := filepath.Rel(volume+`\`, clean)
	if err != nil || rel == ".." || strings.HasPrefix(rel, `..\`) {
		return "", "", fmt.Errorf("source is outside its drive: %s", path)
	}
	return strings.ToUpper(volume), rel, nil
}

func prepareSourceRoots(ctx context.Context, roots []model.Root, mode string, warn func(string)) ([]model.Root, string, func() error, error) {
	if mode == "" || mode == "off" || len(roots) == 0 {
		return roots, "live", func() error { return nil }, nil
	}
	fallback := func(err error) ([]model.Root, string, func() error, error) {
		if mode == "required" {
			return nil, "", nil, err
		}
		if warn != nil {
			warn("VSS unavailable; backing up live files without a point-in-time source snapshot: " + err.Error())
		}
		return roots, "live", func() error { return nil }, nil
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		return fallback(errors.New("run the scheduled agent as LocalSystem or use an elevated terminal"))
	}
	copies := make(map[string]shadowCopy)
	cleanup := func() error {
		var errs []error
		for _, copy := range copies {
			if err := removeShadow(copy.ID); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}
	mapped := make([]model.Root, len(roots))
	for i, root := range roots {
		volume, relative, err := vssVolume(root.Path)
		if err == nil {
			copy, found := copies[volume]
			if !found {
				copy, err = createShadow(ctx, volume)
				if err == nil {
					copies[volume] = copy
				}
			}
			if err == nil {
				root.OriginalPath = root.Path
				root.Path = filepath.Join(copy.Device+`\`, relative)
				_, err = os.Stat(root.Path)
				mapped[i] = root
			}
		}
		if err != nil {
			if cleanupErr := cleanup(); cleanupErr != nil {
				return nil, "", nil, errors.Join(err, fmt.Errorf("VSS cleanup: %w", cleanupErr))
			}
			return fallback(err)
		}
	}
	return mapped, "vss-per-volume", cleanup, nil
}
