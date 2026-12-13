//go:build !windows

package app

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

const maxDaemonRecordSize = 1 << 20

func readDaemonStateFile(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxDaemonRecordSize {
		return nil, errors.New("agent state is not a bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDaemonRecordSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDaemonRecordSize {
		return nil, errors.New("agent state exceeds its size limit")
	}
	return data, nil
}

func publishDaemonState(source, destination string) error {
	return os.Rename(source, destination)
}
