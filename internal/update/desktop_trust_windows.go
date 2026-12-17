//go:build windows

package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/privatefile"
)

const (
	windowsUpdateSystemSID     = "S-1-5-18"
	windowsUpdateAdminsSID     = "S-1-5-32-544"
	windowsUpdateUsersSID      = "S-1-5-32-545"
	windowsTrustedInstallerSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"
)

// TrustedWindowsDesktopTargets verifies both installed programs even for
// a standard desktop token, before asking UAC to open the plan editor.
func TrustedWindowsDesktopTargets() (DesktopTargets, error) {
	targets, err := InstalledDesktopTargets()
	if err != nil {
		return DesktopTargets{}, err
	}
	for _, path := range []string{targets.CLI, targets.GUI} {
		if err := requireTrustedWindowsDesktopFile(path); err != nil {
			return DesktopTargets{}, err
		}
	}
	return targets, nil
}

// checkDesktopPair executes each candidate for its version, including during
// rollback. An elevated update must never execute a user-replaceable .previous
// or staged binary. Test fixtures outside the installed directory are ignored
// only while the current process is also outside that directory.
func requireTrustedDesktopTargets(targets DesktopTargets) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return nil
	}
	if targets.CLI == "" || targets.GUI == "" {
		return errors.New("Windows desktop update requires both executables")
	}
	for _, path := range []string{targets.CLI, targets.GUI} {
		if err := requireTrustedWindowsDesktopFile(path); err != nil {
			return err
		}
	}
	if targets.BundleInfo != "" {
		return errors.New("Windows desktop updates do not use bundle metadata")
	}
	return nil
}

func requireTrustedAutomaticCLI(path string) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return nil
	}
	return requireTrustedWindowsDesktopFile(path)
}

func requireTrustedRollbackSeal(path string) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return nil
	}
	return requireTrustedWindowsDesktopFile(path)
}

func protectRollbackSeal(file *os.File) error {
	return privatefile.RestrictOpen(file, 0600)
}

func requireTrustedWindowsDesktopFile(path string) error {
	programFiles, err := desktopProgramFiles()
	if err != nil {
		return err
	}
	install := filepath.Join(programFiles, "Sovrel")
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// update package tests invoke the same helpers on disposable binaries.
	// Production CLI, GUI and copied workers all execute inside this directory.
	if !windowsUpdateWithin(install, self) && !windowsUpdateWithin(install, path) {
		return nil
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path ||
		!strings.EqualFold(filepath.Clean(filepath.Dir(path)), filepath.Clean(install)) {
		return fmt.Errorf("elevated Windows updater refuses a file outside %s: %s", install, path)
	}
	if err := checkWindowsUpdatePath(programFiles, true, true); err != nil {
		return err
	}
	if err := checkWindowsUpdatePath(install, true, false); err != nil {
		return err
	}
	return checkWindowsUpdatePath(path, false, false)
}

func windowsUpdateWithin(root, path string) bool {
	root, path = filepath.Clean(root), filepath.Clean(path)
	return strings.EqualFold(root, path) || strings.HasPrefix(strings.ToLower(path), strings.ToLower(root)+string(filepath.Separator))
}

func checkWindowsUpdatePath(path string, directory, programFilesParent bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || directory && !info.IsDir() || !directory && !info.Mode().IsRegular() {
		return fmt.Errorf("untrusted desktop update path type: %s", path)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(name)
	if err != nil {
		return err
	}
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("desktop update path is a reparse point: %s", path)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if err := checkWindowsUpdateDescriptor(sd, directory && !programFilesParent, programFilesParent); err != nil {
		return fmt.Errorf("untrusted desktop update path %s: %w", path, err)
	}
	return nil
}

func checkWindowsUpdateDescriptor(sd *windows.SECURITY_DESCRIPTOR, protected, programFilesParent bool) error {
	if sd == nil {
		return errors.New("missing security descriptor")
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return errors.New("missing owner")
	}
	ownerID := owner.String()
	if ownerID != windowsUpdateSystemSID && ownerID != windowsUpdateAdminsSID &&
		!(programFilesParent && ownerID == windowsTrustedInstallerSID) {
		return fmt.Errorf("untrusted owner %s", ownerID)
	}
	control, _, err := sd.Control()
	if err != nil || protected && control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("installation directory inherits permissions")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return errors.New("missing access control list")
	}
	const writeRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
		windows.FILE_WRITE_ATTRIBUTES | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
		windows.GENERIC_WRITE | windows.GENERIC_ALL | 0x40 // FILE_DELETE_CHILD
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("unsupported access control entry")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		switch sid {
		case windowsUpdateSystemSID, windowsUpdateAdminsSID:
			continue
		case windowsTrustedInstallerSID:
			if programFilesParent {
				continue
			}
		case "S-1-3-0": // CREATOR OWNER is inert on the parent itself when inherit-only.
			if programFilesParent && ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
				continue
			}
		}
		if uint32(ace.Mask)&writeRights != 0 {
			return fmt.Errorf("write access granted to %s", sid)
		}
		if !programFilesParent && sid != windowsUpdateUsersSID {
			return fmt.Errorf("unexpected installation reader %s", sid)
		}
	}
	return nil
}
