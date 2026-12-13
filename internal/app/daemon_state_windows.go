package app

import (
	"errors"
	"io"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

const maxDaemonRecordSize = 1 << 20

func readDaemonStateFile(path string) ([]byte, error) {
	var data []byte
	err := retryDaemonStateSharing(func() error {
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		handle, err := windows.CreateFile(name, windows.GENERIC_READ,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return err
		}
		file := os.NewFile(uintptr(handle), path)
		defer file.Close()
		var identity windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(handle, &identity); err != nil {
			return err
		}
		if identity.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
			return errors.New("agent state is not a regular file")
		}
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > maxDaemonRecordSize {
			return errors.New("agent state is not a bounded regular file")
		}
		data, err = io.ReadAll(io.LimitReader(file, maxDaemonRecordSize+1))
		if err != nil {
			return err
		}
		if len(data) > maxDaemonRecordSize {
			return errors.New("agent state exceeds its size limit")
		}
		return nil
	})
	return data, err
}

func publishDaemonState(source, destination string) error {
	return retryDaemonStateSharing(func() error { return os.Rename(source, destination) })
}

func retryDaemonStateSharing(operation func() error) error {
	// An NTFS status read and atomic replacement can temporarily block each other.
	for attempt := 0; ; attempt++ {
		err := operation()
		if attempt == 5 || !daemonStateSharingError(err) {
			return err
		}
		time.Sleep(25 * time.Millisecond << attempt)
	}
}

func daemonStateSharingError(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
