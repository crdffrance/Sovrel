package privatefile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// MakeRestoreTestDir chooses a workspace for temporary restores. The caller
// must restrict the new directory before materializing any backup data.
func MakeRestoreTestDir(cache, pattern string) (string, error) {
	parent, err := restoreTestParent(cache, windows.GetCurrentProcessToken().IsElevated())
	if err != nil {
		return "", err
	}
	return os.MkdirTemp(parent, pattern)
}

func restoreTestParent(cache string, elevated bool) (string, error) {
	// Legacy installs can have a user-readable profile under ProgramData.
	// Keep scratch data out of the system profile for desktop users.
	if elevated || !installedSystemProfilePath(cache) {
		return cache, nil
	}
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(local)
	if err != nil {
		return "", err
	}
	if err := CheckKeyDirectory(local, info); err != nil {
		return "", fmt.Errorf("private restore test folder: %w", err)
	}
	return local, nil
}

// Windows mode bits do not describe an NTFS ACL. Check the DACL explicitly.
func Check(path string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("expected a regular file: %s", path)
	}
	return checkACL(path)
}

func CheckOpen(file *os.File, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("expected a regular file: %s", file.Name())
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	return checkDescriptor(sd)
}

func CheckConfig(path string, info os.FileInfo) error       { return Check(path, info) }
func CheckConfigOpen(file *os.File, info os.FileInfo) error { return CheckOpen(file, info) }

func CheckDirectory(path string, info os.FileInfo) error {
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("expected a real directory: %s", path)
	}
	return checkACL(path)
}

// CheckKeyDirectory permits a personal directory to inherit read-only ACLs
// from its parent. The key itself receives a protected private DACL before it
// is published. A different account must not be able to replace that key by
// modifying its containing directory. Installed system profiles remain strict.
func CheckKeyDirectory(path string, info os.FileInfo) error {
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("expected a real key directory: %s", path)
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
		return fmt.Errorf("key directory is a reparse point: %s", path)
	}
	if installedSystemProfilePath(path) || installedProgramPath(path) {
		return checkACL(path)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	return checkKeyDirectoryDescriptor(sd)
}

func checkKeyDirectoryDescriptor(sd *windows.SECURITY_DESCRIPTOR) error {
	if sd == nil {
		return errors.New("key directory has no security descriptor")
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return errors.New("key directory has no owner")
	}
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	currentID := current.User.Sid.String()
	ownerID := owner.String()
	if ownerID != currentID && ownerID != "S-1-5-18" && ownerID != "S-1-5-32-544" {
		return fmt.Errorf("key directory has an untrusted owner: %s", ownerID)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return errors.New("key directory has no access control list")
	}
	const writeRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
		windows.FILE_WRITE_ATTRIBUTES | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
		windows.GENERIC_WRITE | windows.GENERIC_ALL | 0x40 // FILE_DELETE_CHILD
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("key directory has an unsupported access rule")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		if sid != currentID && sid != "S-1-5-18" && sid != "S-1-5-32-544" && uint32(ace.Mask)&writeRights != 0 {
			return fmt.Errorf("key directory is writable by %s", sid)
		}
	}
	return nil
}

func checkACL(path string) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	return checkDescriptor(sd)
}

func checkDescriptor(sd *windows.SECURITY_DESCRIPTOR) error {
	if sd == nil {
		return errors.New("private file has no security descriptor")
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return errors.New("private file has no owner")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return errors.New("private file has no DACL")
	}
	sddl := sd.String()
	ownerSDDL := ""
	if strings.HasPrefix(sddl, "O:") {
		ownerSDDL = strings.TrimPrefix(sddl, "O:")
		for _, marker := range []string{"G:", "D:", "S:"} {
			if at := strings.Index(ownerSDDL, marker); at >= 0 {
				ownerSDDL = ownerSDDL[:at]
			}
		}
	}
	start := strings.Index(sddl, "D:")
	if start < 0 || !strings.HasPrefix(sddl[start:], "D:P") {
		return errors.New("private file DACL must be protected from inheritance")
	}
	ownerID := owner.String()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	currentUserID := user.User.Sid.String()
	aces := sddl[start+3:]
	if end := strings.Index(aces, "S:"); end >= 0 {
		aces = aces[:end]
	}
	// SDDL may place auto-inheritance control flags between D:P and the ACEs.
	// They do not grant access; the protected-DACL flag above is still required.
	for strings.HasPrefix(aces, "AI") || strings.HasPrefix(aces, "AR") {
		aces = aces[2:]
	}
	for aces != "" {
		if !strings.HasPrefix(aces, "(") {
			return errors.New("private file has an unsupported ACL")
		}
		end := strings.IndexByte(aces, ')')
		if end < 0 {
			return errors.New("private file has an invalid ACL")
		}
		parts := strings.Split(aces[1:end], ";")
		if len(parts) < 6 || (parts[0] != "A" && parts[0] != "D") {
			return errors.New("private file has an unsupported ACL entry")
		}
		if parts[0] == "A" && parts[5] != "SY" && parts[5] != "BA" && parts[5] != "LA" && parts[5] != ownerID && parts[5] != ownerSDDL && parts[5] != currentUserID {
			return fmt.Errorf("private file grants access to %s", parts[5])
		}
		aces = aces[end+1:]
	}
	return nil
}

func Restrict(path string, mode os.FileMode) error {
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	flags := ""
	if mode&0700 == 0700 {
		info, statErr := os.Stat(path)
		if statErr != nil {
			return statErr
		}
		if info.IsDir() {
			flags = "OICI"
		}
	}
	principal := "(A;" + flags + ";FA;;;" + user.User.Sid.String() + ")"
	if installedSystemProfilePath(path) || installedProgramPath(path) {
		// The scheduled agent runs as LocalSystem. A normal desktop token must
		// never be allowed to change a plan that LocalSystem will execute.
		if !token.IsElevated() {
			return errors.New("editing the installed Sovrel profile requires administrator approval")
		}
		principal = ""
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;" + flags + ";FA;;;SY)(A;" + flags + ";FA;;;BA)" + principal)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return err
	}
	if installedSystemProfilePath(path) || installedProgramPath(path) {
		administrators, err := windows.StringToSid("S-1-5-32-544")
		if err != nil {
			return err
		}
		return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, administrators, nil, nil, nil)
	}
	return nil
}

// RestrictOpen verifies that a named handle still refers to the same file
// before changing its ACL through the handle. This prevents a concurrent path
// replacement from redirecting the ACL operation to another Windows file.
func RestrictOpen(file *os.File, mode os.FileMode) error {
	return restrictOpen(file, mode, false)
}

// RestrictRepositoryOpen gives a newly created repository the same protection
// required when the installed CLI and the SYSTEM agent reopen it. Outside
// ProgramData, a personal write grant would fail CheckRootPathForWrite.
func RestrictRepositoryOpen(file *os.File) error {
	system, err := elevatedInstallation()
	if err != nil {
		return err
	}
	return restrictOpen(file, 0700, system)
}

func restrictOpen(file *os.File, mode os.FileMode, systemRepository bool) error {
	if file == nil {
		return errors.New("missing private file handle")
	}
	before, err := file.Stat()
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() && !before.IsDir() {
		return errors.New("private handle is not a regular file or directory")
	}
	current := windows.GetCurrentProcessToken()
	user, err := current.GetTokenUser()
	if err != nil {
		return err
	}
	installed := systemRepository || installedSystemProfilePath(file.Name()) || installedProgramPath(file.Name())
	if installed && !current.IsElevated() {
		return errors.New("editing the installed Sovrel profile requires administrator approval")
	}
	name, err := windows.UTF16PtrFromString(file.Name())
	if err != nil {
		return err
	}
	access := uint32(windows.FILE_READ_ATTRIBUTES | windows.READ_CONTROL | windows.WRITE_DAC)
	if installed {
		access |= windows.WRITE_OWNER
	}
	openFlags := uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if before.IsDir() {
		openFlags |= windows.FILE_FLAG_BACKUP_SEMANTICS
	}
	handle, err := windows.CreateFile(name,
		access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, openFlags, 0)
	if err != nil {
		return fmt.Errorf("open private ACL handle: %w", err)
	}
	defer windows.CloseHandle(handle)
	var originalID, reopenedID windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &originalID); err != nil {
		return err
	}
	if err := windows.GetFileInformationByHandle(handle, &reopenedID); err != nil {
		return err
	}
	if originalID.VolumeSerialNumber != reopenedID.VolumeSerialNumber ||
		originalID.FileIndexHigh != reopenedID.FileIndexHigh ||
		originalID.FileIndexLow != reopenedID.FileIndexLow || !before.IsDir() && reopenedID.NumberOfLinks != 1 {
		return errors.New("private file changed while opening its ACL handle")
	}
	principal := user.User.Sid.String()
	if installed {
		principal = ""
	}
	inheritance := ""
	if before.IsDir() {
		inheritance = "OICI"
	}
	entry := ""
	if principal != "" {
		entry = "(A;" + inheritance + ";FA;;;" + principal + ")"
	}
	if installedProgramPath(file.Name()) && mode.Perm()&0044 != 0 {
		entry += "(A;;GRGX;;;BU)"
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;" + inheritance + ";FA;;;SY)(A;" + inheritance + ";FA;;;BA)" + entry)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	// The Windows DACL controls access; mode only selects read-only Users access
	// for shared installation metadata such as the automatic update policy.
	if err := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("set private ACL through file handle: %w", err)
	}
	if installed {
		owner, err := windows.StringToSid("S-1-5-32-544")
		if err != nil {
			return err
		}
		if err := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil); err != nil {
			return fmt.Errorf("set private owner through file handle: %w", err)
		}
	}
	return nil
}

func installedSystemProfilePath(path string) bool {
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return false
	}
	for _, name := range []string{"Sovrel", "Sovrel-Recovery-Kit"} {
		root := filepath.Clean(filepath.Join(programData, name))
		candidate := filepath.Clean(path)
		if strings.EqualFold(candidate, root) || strings.HasPrefix(strings.ToLower(candidate), strings.ToLower(root)+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func installedProgramPath(path string) bool {
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return false
	}
	root := filepath.Clean(filepath.Join(programFiles, "Sovrel"))
	candidate := filepath.Clean(path)
	return strings.EqualFold(candidate, root) || strings.HasPrefix(strings.ToLower(candidate), strings.ToLower(root)+string(filepath.Separator))
}

func elevatedInstallation() (bool, error) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return false, nil
	}
	self, err := os.Executable()
	if err != nil {
		return false, err
	}
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return false, err
	}
	return strings.EqualFold(filepath.Clean(self), filepath.Join(programFiles, "Sovrel", "sovrel.exe")) ||
		strings.EqualFold(filepath.Clean(self), filepath.Join(programFiles, "Sovrel", "Sovrel-GUI.exe")), nil
}

// CheckRootPathForWrite prevents the installed elevated CLI from creating a
// repository or setup file below a directory controlled by another account.
// Test binaries and ordinary desktop profiles keep their existing behavior.
func CheckRootPathForWrite(path string) error {
	installed, err := elevatedInstallation()
	if err != nil || !installed {
		return err
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("elevated destination must be absolute: %s", path)
	}
	path = filepath.Clean(path)
	if strings.HasPrefix(path, `\\`) {
		return errors.New("use the SMB destination type for network shares")
	}
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return err
	}
	anchors := []string{filepath.Join(programData, "Sovrel"), filepath.Join(programData, "Sovrel-Recovery-Kit")}
	start := filepath.VolumeName(path) + string(filepath.Separator)
	for _, anchor := range anchors {
		if windowsWithin(anchor, path) {
			start = anchor
			break
		}
	}
	return checkWindowsDestinationFrom(start, path)
}

func checkWindowsDestinationFrom(start, path string) error {
	// A standard system volume lets users create a new top-level folder.
	// Only traverse that volume to a pre-existing, independently protected
	// directory. Never create a directory across a user-writable boundary.
	volumeAncestor := filepath.Dir(start) == start && !strings.EqualFold(start, path)
	if err := checkWindowsWriteParent(start, volumeAncestor); err != nil {
		return err
	}
	relative, err := filepath.Rel(start, path)
	if err != nil {
		return err
	}
	current := start
	for i, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == "." {
			continue
		}
		current = filepath.Join(current, part)
		if err := checkWindowsWriteParent(current, false); errors.Is(err, os.ErrNotExist) {
			if i == 0 && volumeAncestor {
				// A privately managed volume can safely create its own first child.
				if err := checkWindowsWriteParent(start, false); err != nil {
					return fmt.Errorf("create an administrator-only folder on %s before choosing it as a backup destination", start)
				}
			}
			return nil
		} else if err != nil {
			return err
		}
	}
	return nil
}

func windowsWithin(root, path string) bool {
	root, path = filepath.Clean(root), filepath.Clean(path)
	return strings.EqualFold(root, path) || strings.HasPrefix(strings.ToLower(path), strings.ToLower(root)+string(filepath.Separator))
}

func checkWindowsWriteParent(path string, volumeAncestor bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attrs, err := windows.GetFileAttributes(name)
	if err != nil {
		return err
	}
	if !info.IsDir() || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("elevated destination requires a real directory: %s", path)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	return checkDestinationACL(sd, path, volumeAncestor)
}

const trustedInstallerSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

func checkDestinationACL(sd *windows.SECURITY_DESCRIPTOR, path string, volumeAncestor bool) error {
	trusted := func(sid string) bool {
		return sid == "S-1-5-18" || sid == "S-1-5-32-544" || volumeAncestor && sid == trustedInstallerSID
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !trusted(owner.String()) {
		return fmt.Errorf("elevated destination has an untrusted owner: %s. Choose an existing folder protected for Administrators and SYSTEM", path)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return fmt.Errorf("elevated destination has no private ACL: %s", path)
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
			return fmt.Errorf("elevated destination has an unsupported ACL: %s", path)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		rights := uint32(writeRights)
		if volumeAncestor {
			// Inherit-only entries do not apply to the root. All child
			// directories are checked separately with the strict policy.
			if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
				continue
			}
			rights &^= windows.FILE_APPEND_DATA // FILE_ADD_SUBDIRECTORY on a directory
		}
		if !trusted(sid) && uint32(ace.Mask)&rights != 0 {
			return fmt.Errorf("elevated destination is writable by %s: %s. Choose an existing folder protected for Administrators and SYSTEM", sid, path)
		}
	}
	return nil
}

// ApplyDirectoryACL lets the interactive backup user and the scheduled SYSTEM
// task share agent state without opening it to accounts outside the cache.
func ApplyDirectoryACL(path, dir string) error {
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

func Preserve(path string, info os.FileInfo, temp *os.File) error {
	if err := Check(path, info); err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(temp.Name(), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return err
	}
	// Ownership normally inherits from the process token. Preserve the old owner
	// when an elevated account has permission to assign it.
	tempSD, err := windows.GetNamedSecurityInfo(temp.Name(), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	tempOwner, _, err := tempSD.Owner()
	if err != nil {
		return err
	}
	if tempOwner.String() == owner.String() {
		return nil
	}
	return windows.SetNamedSecurityInfo(temp.Name(), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil)
}
