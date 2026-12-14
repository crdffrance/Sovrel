//go:build windows

package app

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"unsafe"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/update"
)

var ntQuerySystemInformation = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQuerySystemInformation")

type windowsAgentPlanSeal struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

type windowsAgentRebootSeal struct {
	Boot      string                 `json:"boot"`
	BootEpoch uint64                 `json:"boot_epoch"`
	Plans     []windowsAgentPlanSeal `json:"plans"`
}

// The seal binds administrator review to the exact plans that will be run by
// LocalSystem. In particular, deleting a plan through an old open directory
// handle before reboot cannot silently turn a reviewed installation empty.
func windowsAgentPlanManifest(configPath string) ([]windowsAgentPlanSeal, error) {
	plans, err := ListPlans(configPath)
	if err != nil {
		return nil, err
	}
	seals := make([]windowsAgentPlanSeal, 0, len(plans))
	for _, plan := range plans {
		info, err := os.Lstat(plan.Config)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > 16<<20 {
			return nil, fmt.Errorf("cannot seal non-regular or oversized plan: %s", plan.Name)
		}
		file, err := os.Open(plan.Config)
		if err != nil {
			return nil, err
		}
		opened, err := file.Stat()
		if err != nil || !os.SameFile(info, opened) {
			file.Close()
			return nil, fmt.Errorf("plan changed while sealing: %s", plan.Name)
		}
		hash := sha256.New()
		n, err := io.Copy(hash, io.LimitReader(file, 16<<20+1))
		closeErr := file.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if n > 16<<20 {
			return nil, fmt.Errorf("plan exceeds sealing size limit: %s", plan.Name)
		}
		seals = append(seals, windowsAgentPlanSeal{Name: plan.Name, SHA256: hex.EncodeToString(hash.Sum(nil))})
	}
	sort.Slice(seals, func(i, j int) bool { return seals[i].Name < seals[j].Name })
	return seals, nil
}

// SystemBootEnvironmentInformation has the loader's boot GUID in its first
// 16 bytes. Some virtual machines keep it across restarts, so BootTime below
// is the actual reboot gate. Unknown Windows layouts fail closed.
func windowsBootIdentifier() ([16]byte, error) {
	var result [16]byte
	for _, size := range []int{32, 24, 16, 64} {
		buffer := make([]byte, size)
		status, _, _ := ntQuerySystemInformation.Call(0x5a, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), 0)
		if uint32(status) == 0 {
			copy(result[:], buffer[:16])
			if result == [16]byte{} {
				return result, errors.New("Windows did not report a boot identifier")
			}
			return result, nil
		}
	}
	return result, errors.New("Windows could not verify the current boot session")
}

// BootIdentifier can identify the boot entry across warm VM restarts. The
// kernel's BootTime (FILETIME) changes on an actual new boot and is used for
// the migration gate. A normal user cannot adjust the system clock.
func windowsBootEpoch() (uint64, error) {
	var buffer [48]byte
	status, _, _ := ntQuerySystemInformation.Call(0x03, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), 0)
	if uint32(status) != 0 {
		return 0, errors.New("Windows could not verify its boot time")
	}
	epoch := binary.LittleEndian.Uint64(buffer[:8])
	if epoch == 0 {
		return 0, errors.New("Windows reported an empty boot time")
	}
	return epoch, nil
}

func windowsAgentRebootMarker() (string, error) {
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(targets.CLI), "agent-reboot-required"), nil
}

func writeWindowsAgentRebootMarker(plans []windowsAgentPlanSeal) error {
	identifier, err := windowsBootIdentifier()
	if err != nil {
		return err
	}
	epoch, err := windowsBootEpoch()
	if err != nil {
		return err
	}
	seal, err := json.Marshal(windowsAgentRebootSeal{Boot: hex.EncodeToString(identifier[:]), BootEpoch: epoch, Plans: plans})
	if err != nil {
		return err
	}
	marker, err := windowsAgentRebootMarker()
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(marker), ".sovrel-reboot-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)")
	if err != nil {
		temp.Close()
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		temp.Close()
		return err
	}
	admins, err := windows.StringToSid(windowsAdminsSID)
	if err != nil {
		temp.Close()
		return err
	}
	if err := windows.SetNamedSecurityInfo(temp.Name(), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		admins, nil, dacl, nil); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(seal); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), marker)
}

// A migration changes the owner and ACL of formerly user-writable directories.
// Old already-open Windows handles keep their granted rights until a reboot.
func checkWindowsAgentReboot(approveAfterReboot bool) error {
	marker, err := windowsAgentRebootMarker()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(marker)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var seal windowsAgentRebootSeal
	if len(data) > 1<<20 || json.Unmarshal(data, &seal) != nil {
		return errors.New("invalid system-agent reboot seal; repair the Sovrel installation as administrator")
	}
	previous, err := hex.DecodeString(seal.Boot)
	if err != nil || len(previous) != 16 || seal.BootEpoch == 0 {
		return errors.New("invalid system-agent reboot marker; repair the Sovrel installation as administrator")
	}
	currentEpoch, err := windowsBootEpoch()
	if err != nil {
		return err
	}
	if currentEpoch == seal.BootEpoch {
		return errors.New("restart Windows after 'sovrel agent secure' before enabling the LocalSystem agent")
	}
	if !approveAfterReboot {
		return errors.New("review the secured plans, then run 'sovrel agent enable --user root' as administrator")
	}
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	currentPlans, err := windowsAgentPlanManifest(layout.config)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(currentPlans, seal.Plans) {
		return errors.New("backup plans changed after administrator review; run 'sovrel agent secure' again before enabling the LocalSystem agent")
	}
	return os.Remove(marker)
}
