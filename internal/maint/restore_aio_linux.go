//go:build linux && (amd64 || arm64)

package maint

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Linux UAPI <linux/aio_abi.h>, little-endian 64-bit ABIs only. The kernel
// copies these control blocks at submission. There are no userspace I/O
// buffers: each operation is a full fsync, including file metadata.
type syncRequest struct {
	cookie     uint64
	key, flags uint32
	opcode     uint16
	priority   int16
	fd         uint32
	unused     [5]uint64
}

type syncEvent struct {
	cookie, object   uint64
	result, reserved int64
}

type aioSync struct {
	handle uintptr
	ops    []syncRequest
	ptrs   []*syncRequest
	events []syncEvent
}

// A memory filesystem has no device latency to hide. Do not spend
// descriptors or kernel AIO slots on it, or on an unknown destination.
func supportsSyncGroups(state *restoreState) bool {
	if state.marker == nil {
		return false
	}
	var stat unix.Statfs_t
	return unix.Fstatfs(int(state.marker.Fd()), &stat) == nil && stat.Type != unix.TMPFS_MAGIC && stat.Type != unix.RAMFS_MAGIC
}

func newFileSync(limit int) fileSyncer {
	var lim unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_NOFILE, &lim) != nil || lim.Cur < uint64(limit)*4 {
		return nil
	}
	var handle uintptr
	_, _, errno := unix.Syscall(unix.SYS_IO_SETUP, uintptr(limit), uintptr(unsafe.Pointer(&handle)), 0)
	if errno != 0 {
		return nil
	}
	a := &aioSync{handle: handle, ops: make([]syncRequest, limit), ptrs: make([]*syncRequest, limit), events: make([]syncEvent, limit)}
	const iocbCmdFsync = 2
	for i := range a.ops {
		a.ops[i] = syncRequest{cookie: uint64(i + 1), opcode: iocbCmdFsync}
		a.ptrs[i] = &a.ops[i]
	}
	return a
}

func (a *aioSync) close() error {
	if a.handle == 0 {
		return nil
	}
	for {
		_, _, err := unix.Syscall(unix.SYS_IO_DESTROY, a.handle, 0, 0)
		if err == unix.EINTR {
			continue
		}
		if err != 0 {
			return fmt.Errorf("destroy file sync queue: %w", err)
		}
		a.handle = 0
		return nil
	}
}

// Reap all submitted requests, even on cancellation or a failed fsync.
// A short submission leaves the suffix for ordinary file-by-file sync.
func (a *aioSync) sync(files []pendingFile) (int, error) {
	if len(files) == 0 || len(files) > len(a.ops) {
		return 0, errors.New("invalid file sync batch size")
	}
	for i := range files {
		if files[i].rawPlusOne != 0 {
			a.ops[i].fd = uint32(files[i].rawPlusOne - 1)
		} else {
			a.ops[i].fd = uint32(files[i].out.Fd())
		}
	}
	defer runtime.KeepAlive(files)
	n, _, err := unix.Syscall(unix.SYS_IO_SUBMIT, a.handle, uintptr(len(files)), uintptr(unsafe.Pointer(&a.ptrs[0])))
	runtime.KeepAlive(a.ptrs)
	if err != 0 {
		switch err {
		case unix.EINTR, unix.EAGAIN, unix.ENOSYS, unix.EINVAL, unix.EPERM, unix.EOPNOTSUPP:
			return 0, nil
		}
		return 0, fmt.Errorf("submit file sync: %w", err)
	}
	if n > uintptr(len(files)) {
		return 0, errors.Join(errors.New("invalid file sync count"), a.close())
	}
	for i := 0; i < int(n); {
		left := n - uintptr(i)
		got, _, errno := unix.Syscall6(unix.SYS_IO_GETEVENTS, a.handle, left, left, uintptr(unsafe.Pointer(&a.events[i])), 0, 0)
		if errno == unix.EINTR {
			continue
		}
		if errno != 0 {
			return 0, errors.Join(fmt.Errorf("wait for file sync: %w", errno), a.close())
		}
		if got == 0 || got > left {
			return 0, errors.Join(errors.New("incomplete file sync"), a.close())
		}
		i += int(got)
	}
	return int(n), checkSyncResults(files[:n], a.events[:n])
}

func checkSyncResults(files []pendingFile, events []syncEvent) error {
	var done [syncWindow]bool
	if len(files) != len(events) || len(files) > len(done) {
		return errors.New("incomplete file sync")
	}
	for _, e := range events {
		if e.cookie == 0 || e.cookie > uint64(len(files)) || done[e.cookie-1] {
			return errors.New("unexpected file sync completion")
		}
		i := e.cookie - 1
		done[i] = true
		if e.result < 0 {
			return fmt.Errorf("sync %s: %w", files[i].name, unix.Errno(-e.result))
		}
		if e.result != 0 || e.reserved != 0 {
			return errors.New("invalid file sync result")
		}
	}
	return nil
}
