//go:build linux && (amd64 || arm64)

package maint

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Linux UAPI linux/btrfs.h, identical on amd64 and arm64.
// FS_INFO returns a 1024-byte struct with the 16-byte FSID at offset 16.
// START_SYNC accepts a null transaction ID if the caller won't wait for it.
const (
	btrfsFSInfo    = 0x8400941f
	btrfsStartSync = 0x80089418
)

// A transaction can accumulate many times the restored payload in quota
// reservations. Only consider an early commit above both an absolute floor
// and a fraction of this filesystem's capacity. These are accounting counters,
// not bytes of user data. Never multiply a potentially large block count.
func highReservation(input io.Reader, blocks uint64, bsize int64, finishing bool) bool {
	if bsize <= 0 || blocks == 0 {
		return false
	}
	v, err := io.ReadAll(io.LimitReader(input, 32))
	if err != nil || len(v) == 32 {
		return false
	}
	reserved, err := strconv.ParseUint(strings.TrimSuffix(string(v), "\n"), 10, 64)
	// Leave extra headroom for the next command on a shared filesystem.
	// In the middle of a restore use the higher threshold to avoid making
	// the active workers wait for frequent commits.
	limit := (blocks - 1) / 3
	if finishing {
		limit = (blocks - 1) / 4
	}
	return err == nil && reserved >= 16<<30 && reserved/uint64(bsize) > limit
}

// Resolve only the destination subvolume, from its existing descriptor.
// Older kernels, hidden sysfs, no quotas and restricted processes all retain
// the normal kernel commit policy. No path from the archive is used here.
func btrfsPressure(f *os.File, finishing bool) bool {
	defer runtime.KeepAlive(f)
	fd := int(f.Fd())
	var fs unix.Statfs_t
	if unix.Fstatfs(fd, &fs) != nil || fs.Type != unix.BTRFS_SUPER_MAGIC {
		return false
	}
	var st unix.Statx_t
	if unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_SUBVOL, &st) != nil || st.Mask&unix.STATX_SUBVOL == 0 || st.Subvol == 0 {
		return false
	}
	var info [1024]byte
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), btrfsFSInfo, uintptr(unsafe.Pointer(&info))); e != 0 {
		return false
	}
	id := info[16:32]
	name := fmt.Sprintf("%x-%x-%x-%x-%x/qgroups/0_%d/rsv_meta_pertrans", id[:4], id[4:6], id[6:8], id[8:10], id[10:], st.Subvol)
	raw, err := unix.Open("/sys/fs/btrfs/"+name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	file := os.NewFile(uintptr(raw), name)
	defer file.Close()
	var sys unix.Statfs_t
	if unix.Fstatfs(int(file.Fd()), &sys) != nil || sys.Type != unix.SYSFS_MAGIC {
		return false
	}
	return highReservation(file, fs.Blocks, fs.Bsize, finishing)
}

// Request (but do not wait for) a filesystem-wide transaction commit. It
// is only a scheduling hint. It cannot satisfy a single required sync or
// turn a failed restore into a success. Denied/unsupported hints are safe.
func hintBtrfsCommit(f *os.File, finishing bool) {
	if btrfsPressure(f, finishing) {
		_ = unix.IoctlSetInt(int(f.Fd()), btrfsStartSync, 0)
		runtime.KeepAlive(f)
	}
}

type restoreWritebackKey struct{}
type restoreWriteback struct {
	mu     sync.Mutex
	closed bool
	dest   *os.File
}

// WithRestoreWriteback gives one restore a place to defer its optional
// commit hint until after the ticket, repository lock and logs are closed.
// Call finish on every exit. A failed or cancelled restore only releases
// the handle. Never reopen the destination by name after restoring.
func WithRestoreWriteback(ctx context.Context) (context.Context, func(bool)) {
	w := new(restoreWriteback)
	return context.WithValue(ctx, restoreWritebackKey{}, w), func(success bool) {
		w.finish(success && ctx.Err() == nil, func(f *os.File) { hintBtrfsCommit(f, true) })
	}
}

func (w *restoreWriteback) pin(root *os.Root) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed && w.dest == nil {
		w.dest, _ = root.Open(".")
	}
}

func (w *restoreWriteback) finish(success bool, hint func(*os.File)) {
	w.mu.Lock()
	f := w.dest
	w.dest = nil
	w.closed = true
	w.mu.Unlock()
	if f != nil {
		defer f.Close()
		if success {
			hint(f)
		}
	}
}

func largeBtrfsTarget(d *denseTree, marker *os.File) bool {
	if d == nil || d.count < 1<<16 || d.bytes <= int64(d.count)*512 || marker == nil {
		return false
	}
	var fs unix.Statfs_t
	defer runtime.KeepAlive(marker)
	return unix.Fstatfs(int(marker.Fd()), &fs) == nil && fs.Type == unix.BTRFS_SUPER_MAGIC
}

// Check only after whole published directories, at most once per 128K
// files. A directory is smaller than the interval. The atomic count makes
// the worker crossing the boundary the sole requester. Near the end let
// the outer operation close the ticket and release its lock first.
func needsReservationCheck(done, added, total int64) bool {
	const interval = 1 << 17
	return total-done >= 1<<16 && done/interval != (done-added)/interval
}

// Local to one grouped restore. Two long batches must agree before the
// last two writers share one lane. Do not block unrelated restores or
// serialize normal Btrfs workloads. A short quiet period restores capacity.
type leafPressure struct {
	mu              sync.Mutex
	lane            sync.Mutex
	lastSlow, until time.Time
}

func (p *leafPressure) observe(now time.Time, elapsed time.Duration) {
	if elapsed < 100*time.Millisecond {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.lastSlow.IsZero() && now.Sub(p.lastSlow) < time.Second {
		p.until = now.Add(500 * time.Millisecond)
	}
	p.lastSlow = now
}
func (p *leafPressure) constrained(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return now.Before(p.until)
}
