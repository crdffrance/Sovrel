//go:build windows

package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/update"
)

const (
	windowsSystemSID = "S-1-5-18"
	windowsAdminsSID = "S-1-5-32-544"
)

// ErrWindowsProfileACL marks a profile that needs explicit administrator review.
// Missing files, links and pending reboot seals must not trigger migration.
var ErrWindowsProfileACL = errors.New("Windows profile permissions require review")

// ValidateWindowsDesktopProfile must succeed in the elevated desktop process.
// An unelevated caller may be unable to inspect even the profile directory.
func ValidateWindowsDesktopProfile() error {
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	if err := checkWindowsAgentReboot(false); err != nil {
		return err
	}
	return validateWindowsPlanList(layout.config)
}

func validateWindowsPlanList(config string) error {
	if err := checkWindowsProfilePaths(config, ""); err != nil {
		return err
	}
	plans, err := ListPlans(config)
	if err != nil {
		return err
	}
	for _, plan := range plans {
		if err := checkWindowsProfilePaths(config, plan.Config); err != nil {
			return err
		}
	}
	return nil
}

// checkSystemAgentPlanAccess is deliberately stricter than the normal private
// file check. A desktop account may own its own backups, but its writable
// configuration cannot instruct the LocalSystem scheduler to read new paths.
func checkSystemAgentPlanAccess(defaultConfig, planConfig string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if user.User.Sid.String() != windowsSystemSID {
		if !windows.GetCurrentProcessToken().IsElevated() {
			return nil
		}
		targets, err := update.InstalledDesktopTargets()
		if err != nil {
			return err
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		if !strings.EqualFold(filepath.Clean(self), filepath.Clean(targets.CLI)) {
			return nil // Disposable test binaries have separate local fixtures.
		}
	}
	if err := checkWindowsAgentReboot(false); err != nil {
		return err
	}
	return checkWindowsAgentProfile(defaultConfig, planConfig)
}

func checkWindowsAgentProfile(defaultConfig, planConfig string) error {
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(self), filepath.Clean(targets.CLI)) {
		return errors.New("the LocalSystem agent requires the installed Sovrel executable")
	}
	for _, item := range []struct {
		path      string
		directory bool
	}{{filepath.Dir(targets.CLI), true}, {targets.CLI, false}} {
		if err := checkWindowsProgramPath(item.path, item.directory); err != nil {
			return err
		}
	}
	return checkWindowsProfilePaths(defaultConfig, planConfig)
}

func checkWindowsProfilePaths(defaultConfig, planConfig string) error {
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(defaultConfig), filepath.Clean(layout.config)) {
		return errors.New("the LocalSystem agent requires the installed Sovrel profile")
	}
	if err := checkWindowsAgentPath(layout.admin, true, false); err != nil {
		return err
	}
	if err := checkWindowsAgentPath(plansRoot(layout.config), true, true); err != nil {
		return err
	}
	if planConfig == "" {
		return nil
	}
	config := filepath.Clean(planConfig)
	if !strings.EqualFold(config, layout.config) {
		plansDir := plansRoot(layout.config)
		if !windowsPathWithin(plansDir, config) || !strings.EqualFold(filepath.Base(config), "config.yaml") ||
			!strings.EqualFold(filepath.Dir(filepath.Dir(config)), plansDir) {
			return fmt.Errorf("the LocalSystem agent refuses a plan outside %s", plansDir)
		}
		if err := checkWindowsAgentPath(filepath.Dir(config), true, false); err != nil {
			return err
		}
	}
	if err := checkWindowsAgentPath(config, false, false); err != nil {
		return err
	}
	c, err := readConfig(config)
	if err != nil {
		return err
	}
	for _, item := range []struct {
		path      string
		directory bool
	}{
		{c.CacheDir, true},
		{c.LocalVault, false},
		{c.SecretFile, false},
		{c.PublicKey, false},
	} {
		if item.path == "" || !windowsPathWithin(layout.admin, item.path) {
			return fmt.Errorf("the LocalSystem agent requires its cache, vault and keys under %s", layout.admin)
		}
		start := filepath.Clean(item.path)
		for path := start; !strings.EqualFold(path, layout.admin); path = filepath.Dir(path) {
			if err := checkWindowsAgentPath(path, item.directory || !strings.EqualFold(path, start), true); err != nil {
				return err
			}
		}
	}
	for _, job := range c.Jobs {
		if job.Database == nil || job.Database.DefaultsFile == "" {
			continue
		}
		if !windowsPathWithin(layout.admin, job.Database.DefaultsFile) {
			return fmt.Errorf("the LocalSystem agent requires database credential files under %s", layout.admin)
		}
		start := filepath.Clean(job.Database.DefaultsFile)
		for path := start; !strings.EqualFold(path, layout.admin); path = filepath.Dir(path) {
			if err := checkWindowsAgentPath(path, !strings.EqualFold(path, start), false); err != nil {
				return err
			}
		}
	}
	return nil
}

func windowsPathWithin(root, path string) bool {
	root, path = filepath.Clean(root), filepath.Clean(path)
	return strings.EqualFold(root, path) || strings.HasPrefix(strings.ToLower(path), strings.ToLower(root)+string(filepath.Separator))
}

func checkWindowsAgentPath(path string, directory, optional bool) error {
	info, err := os.Lstat(path)
	if optional && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || directory && !info.IsDir() || !directory && !info.Mode().IsRegular() {
		return fmt.Errorf("the LocalSystem agent refuses a linked or non-regular profile path: %s", path)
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
		return fmt.Errorf("the LocalSystem agent refuses a reparse point: %s", path)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if err := checkWindowsSystemDescriptor(sd); err != nil {
		return fmt.Errorf("the LocalSystem agent cannot use %s: %w: %w. Review the plan as administrator and protect its profile before re-enabling the agent", path, ErrWindowsProfileACL, err)
	}
	return nil
}

func checkWindowsSystemDescriptor(sd *windows.SECURITY_DESCRIPTOR) error {
	return checkWindowsOwnerAndACL(sd, false)
}

func checkWindowsExecutableDescriptor(sd *windows.SECURITY_DESCRIPTOR) error {
	return checkWindowsOwnerAndACL(sd, true)
}

func checkWindowsOwnerAndACL(sd *windows.SECURITY_DESCRIPTOR, allowReadOnlyUsers bool) error {
	if sd == nil {
		return errors.New("missing security descriptor")
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || owner.String() != windowsSystemSID && owner.String() != windowsAdminsSID {
		return errors.New("profile owner is not SYSTEM or Administrators")
	}
	control, _, err := sd.Control()
	if err != nil || !allowReadOnlyUsers && control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("profile ACL inherits permissions")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return errors.New("profile has no access control list")
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("profile has an unsupported ACL entry")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		if sid != windowsSystemSID && sid != windowsAdminsSID {
			const writeRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
				windows.FILE_WRITE_ATTRIBUTES | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
				windows.GENERIC_WRITE | windows.GENERIC_ALL | 0x40 // FILE_DELETE_CHILD for directories
			if allowReadOnlyUsers && uint32(ace.Mask)&writeRights == 0 {
				continue
			}
			return fmt.Errorf("profile grants access to %s", sid)
		}
	}
	return nil
}

func checkWindowsProgramPath(path string, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || directory && !info.IsDir() || !directory && !info.Mode().IsRegular() {
		return fmt.Errorf("the LocalSystem agent refuses a linked program path: %s", path)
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
		return fmt.Errorf("the LocalSystem agent refuses a program reparse point: %s", path)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if err := checkWindowsExecutableDescriptor(sd); err != nil {
		return fmt.Errorf("unsafe installed program path %s: %w; run the Sovrel installer as administrator", path, err)
	}
	return nil
}
