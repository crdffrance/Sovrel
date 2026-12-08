package privatefile

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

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
	sd, err := windows.SecurityDescriptorFromString("D:P(A;" + flags + ";FA;;;SY)(A;" + flags + ";FA;;;BA)(A;" + flags + ";FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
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
