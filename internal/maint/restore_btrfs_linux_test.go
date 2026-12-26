//go:build linux && (amd64 || arm64)

package maint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"golang.org/x/sys/unix"
)

func TestBtrfsReservationThreshold(t *testing.T) {
	const block = 4096
	const perGiB = 1 << 30 / block
	for _, tc := range []struct {
		input  string
		blocks uint64
		size   int64
		want   bool
	}{
		{fmt.Sprint(16 << 30), 48 * perGiB, block, true},
		{fmt.Sprintln(36 << 30), 108 * perGiB, block, true},
		{fmt.Sprint(36 << 30), 108*perGiB + 1, block, false},
		{fmt.Sprint(16<<30 - 1), 24 * perGiB, block, false},
		{fmt.Sprint(16 << 30), 0, block, false},
		{fmt.Sprint(16 << 30), 48 * perGiB, 0, false},
		{fmt.Sprint(16 << 30), 48 * perGiB, -1, false},
		{"18446744073709551615", math.MaxUint64, block, false},
		{"18446744073709551616", 64 * perGiB, block, false},
		{"90000000000\n1", 64 * perGiB, block, false},
		{"-90000000000", 64 * perGiB, block, false},
		{"", 64 * perGiB, block, false},
		{strings.Repeat("0", 40) + "90000000000", 64 * perGiB, block, false},
	} {
		if got := highReservation(strings.NewReader(tc.input), tc.blocks, tc.size, false); got != tc.want {
			t.Errorf("%+v got %v", tc, got)
		}
	}
	if highReservation(io.MultiReader(strings.NewReader("90000000000"), iotest.ErrReader(io.ErrUnexpectedEOF)), 64*perGiB, block, true) {
		t.Fatal("partial counter read accepted")
	}
}

func TestBtrfsHeadroomAtCompletion(t *testing.T) {
	const bsize = 4096
	const blocks = (96 << 30) / bsize
	high := func(reserved int64, finishing bool) bool {
		return highReservation(strings.NewReader(fmt.Sprint(reserved)), blocks, bsize, finishing)
	}
	if high(24<<30-1, true) || !high(24<<30, true) || high(24<<30, false) || !high(32<<30, false) {
		t.Fatal("unexpected headroom")
	}
}

func TestBtrfsWritebackOwnsDestination(t *testing.T) {
	base := t.TempDir()
	dest := filepath.Join(base, "target")
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	old, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	var w restoreWriteback
	w.pin(root)
	first := w.dest
	w.pin(root)
	if first == nil || w.dest != first {
		t.Fatal("expected a single descriptor")
	}
	if err := os.Rename(dest, dest+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	called := 0
	check := func(f *os.File) {
		called++
		info, err := f.Stat()
		if err != nil || !os.SameFile(info, old) {
			t.Errorf("destination was reopened by name: %v", err)
		}
	}
	w.finish(true, check)
	w.pin(root)
	w.finish(true, check)
	if called != 1 || w.dest != nil {
		t.Fatalf("writeback count %d", called)
	}
	if _, err := first.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("descriptor leaked: %v", err)
	}
}

func TestBtrfsWritebackFailedAndConcurrent(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	w := new(restoreWriteback)
	w.pin(root)
	w.finish(false, func(*os.File) { t.Error("requested a commit after failure") })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx, finish := WithRestoreWriteback(ctx)
	a := ctx.Value(restoreWritebackKey{}).(*restoreWriteback)
	bCtx, finishB := WithRestoreWriteback(t.Context())
	b := bCtx.Value(restoreWritebackKey{}).(*restoreWriteback)
	a.pin(root)
	b.pin(root)
	f := a.dest
	if f == nil || b.dest == nil {
		t.Fatal("missing destination")
	}
	cancel()
	finish(true)
	if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatal("cancelled descriptor leaked")
	}
	if _, err := b.dest.Stat(); err != nil {
		t.Fatal("closing one operation affected another", err)
	}
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() { b.pin(root) })
		wg.Go(func() { finishB(false) })
	}
	wg.Wait()
	if b.dest != nil || !b.closed {
		t.Fatal("writeback left a dangling descriptor")
	}
}

func TestBtrfsLargeTarget(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "marker")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var fs unix.Statfs_t
	if err := unix.Fstatfs(int(f.Fd()), &fs); err != nil {
		t.Fatal(err)
	}
	const threshold = 65536
	for _, d := range []*denseTree{nil, {count: threshold - 1, bytes: 1024 * threshold}, {count: threshold, bytes: 512 * threshold}} {
		if largeBtrfsTarget(d, f) {
			t.Fatalf("ineligible tree %+v", d)
		}
	}
	d := &denseTree{count: threshold, bytes: 512*threshold + 1}
	if largeBtrfsTarget(d, nil) || largeBtrfsTarget(d, f) != (fs.Type == unix.BTRFS_SUPER_MAGIC) {
		t.Fatal("wrong filesystem gate")
	}
	if fs.Type != unix.BTRFS_SUPER_MAGIC && btrfsPressure(f, true) {
		t.Fatal("used Btrfs on another filesystem")
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if largeBtrfsTarget(d, f) || btrfsPressure(f, true) {
		t.Fatal("used closed descriptor")
	}
}

func TestBtrfsReservationCheckSpacing(t *testing.T) {
	const step = 1 << 17
	if maxLeafFiles >= step {
		t.Fatal("check spacing must exceed maximum directory size")
	}
	for _, tc := range []struct {
		done, added, total int64
		want               bool
	}{
		{step - 1, 1024, step * 4, false},
		{step, 1024, step * 4, true},
		{step + 17, 1024, step * 4, true},
		{step + 1024, 1024, step * 4, false},
		{2 * step, 1024, 2*step + 65536, true},
		{2 * step, 1024, 2*step + 65535, false},
		{2 * step, 1024, 2 * step, false},
	} {
		if needsReservationCheck(tc.done, tc.added, tc.total) != tc.want {
			t.Errorf("%+v", tc)
		}
	}
}

func TestLeafPressureDecays(t *testing.T) {
	var p leafPressure
	now := time.Unix(100, 0)
	p.observe(now, time.Second)
	p.observe(now.Add(time.Millisecond), 90*time.Millisecond)
	if p.constrained(now.Add(2 * time.Millisecond)) {
		t.Fatal("one isolated stall")
	}
	p.observe(now.Add(time.Second*2), time.Second)
	if p.constrained(now.Add(time.Second * 2)) {
		t.Fatal("stale stall")
	}
	p.observe(now.Add(time.Second*2+time.Millisecond), time.Second)
	if !p.constrained(now.Add(time.Second*2+2*time.Millisecond)) || p.constrained(now.Add(3*time.Second)) {
		t.Fatal("incorrect pressure decay")
	}
}
