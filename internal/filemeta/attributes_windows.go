package filemeta

import (
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
)

func Read(f *os.File) (map[string][]byte, error) {
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	s := sd.String()
	if acl == nil || s == "" {
		return nil, errors.New("cannot preserve a null Windows DACL")
	}
	return map[string][]byte{"windows.dacl": []byte(s)}, nil
}

func Apply(f *os.File, attrs map[string][]byte) error {
	if len(attrs) != 1 || len(attrs["windows.dacl"]) == 0 {
		return errors.New("unsupported metadata on Windows")
	}
	sd, err := windows.SecurityDescriptorFromString(string(attrs["windows.dacl"]))
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if acl == nil {
		return errors.New("refusing a null DACL")
	}
	name, err := windows.UTF16PtrFromString(f.Name())
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.WRITE_DAC|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("open DACL handle: %w", err)
	}
	defer windows.CloseHandle(h)
	var a, b windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &a); err != nil {
		return err
	}
	if err = windows.GetFileInformationByHandle(h, &b); err != nil {
		return err
	}
	if b.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || a.VolumeSerialNumber != b.VolumeSerialNumber || a.FileIndexLow != b.FileIndexLow || a.FileIndexHigh != b.FileIndexHigh {
		return errors.New("file changed before applying DACL")
	}
	if err := windows.SetSecurityInfo(windows.Handle(h), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return fmt.Errorf("set DACL: %w", err)
	}
	return nil
}
