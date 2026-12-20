package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/model"
)

func TestSQLQueueExternalAndDefault(t *testing.T) {
	for _, shared := range []bool{false, true} {
		dir := t.TempDir()
		path := ""
		log := newRunLog(io.Discard)
		var release func()
		if shared {
			path = filepath.Join(dir, "external.lock")
			f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err = filelock.Lock(f); err != nil {
				t.Fatal(err)
			}
			release = func() { f.Close() }
		} else {
			var err error
			release, err = waitSQLSlot(t.Context(), dir, path, log)
			if err != nil {
				t.Fatal(err)
			}
		}
		defer release()
		var buf bytes.Buffer
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		_, err := waitSQLSlot(ctx, dir, path, newRunLog(&buf))
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(buf.String(), "Waiting for another SQL export") {
			t.Fatalf("did not queue: %s %v", buf.String(), err)
		}
		release()
		ctx, cancel = context.WithTimeout(t.Context(), 3*time.Second)
		next, err := waitSQLSlot(ctx, dir, path, log)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		next()
		next()
	}
}
func TestSQLQueueRefusesMissingAndUnsafe(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.lock")
	invalid := []string{missing, "relative.lock", dir}
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link.lock")
		if err := os.Symlink(missing, link); err != nil {
			t.Fatal(err)
		}
		invalid = append(invalid, link)
	}
	for _, path := range invalid {
		if release, err := waitSQLSlot(t.Context(), dir, path, newRunLog(io.Discard)); err == nil {
			release()
			t.Fatalf("accepted %q", path)
		}
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestSQLMeterUsesSeparateClocks(t *testing.T) {
	var buf bytes.Buffer
	l := newRunLog(&buf)
	p := newBackupProgress(&buf, "db", 0, 300<<20)
	p.sink = "S3"
	l.progress = p
	m := &sqlMeter{job: "db", log: l}
	p.sql = m
	m.begin()
	m.start = time.Now().Add(-100 * time.Second)
	m.next("items")
	m.bytes.Store(150 << 20)
	p.update(model.Stats{UploadedBytes: 4 << 20, UploadTime: 2 * time.Second, ProcessedBytes: 100 << 20, ReusedBytes: 75 << 20, NewBytes: 25 << 20})
	m.next("empty")
	m.complete()
	for _, want := range []string{"SQL 50%", "reused 75.0 MiB (dedup 75.0%)", "1.5 MiB/s", "ETA ~1m40s", "S3 4.0 MiB (2.0 MiB/s)", `Exported db table "items" in`, `Exported db table "empty" in`} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("missing %s: %s", want, buf.String())
		}
	}
	if sqlETA(3, 2, time.Minute) != "" || sqlETA(0, 42, time.Minute) != "" || sqlETA(1, 0, time.Minute) != "" {
		t.Fatal("bogus ETA")
	}
}

func TestSQLQueueCounters(t *testing.T) {
	var buf bytes.Buffer
	l := newRunLog(&buf)
	p := newBackupProgress(&buf, "db", 0, 0)
	l.progress = p
	m := &sqlMeter{job: "db", log: l}
	p.sql = m
	m.begin()
	m.staged.Store(2 << 20)
	m.latest = model.Stats{ProcessedBytes: 6 << 20, PendingPackBytes: 1 << 20, ReusedBytes: 4 << 20, SavedBytes: 1 << 20}
	var event model.Stats
	p.notify = func(s model.Stats) { event = s }
	m.add(9 << 20)
	if event.SQLExportedBytes != 9<<20 {
		t.Fatal(event)
	}
	for _, label := range []string{"queued 4.0 MiB", "reused 4.0 MiB", "compression saved 1.0 MiB", "staged 2.0 MiB"} {
		if !strings.Contains(buf.String(), label) {
			t.Fatal(label, buf.String())
		}
	}
}

func TestSQLCompressionMonitorCancellation(t *testing.T) {
	sampling := make(chan int, 1)
	width, stop := compressionBudget(t.Context(), int(^uint(0)>>1), func(ctx context.Context, n int) int {
		sampling <- n
		<-ctx.Done()
		return n
	})
	if n := <-sampling; n != 4 {
		stop()
		t.Fatalf("unexpected compression ceiling %d", n)
	}
	if width() != 1 {
		t.Fatal("should begin conservatively")
	}
	stop()
	if width() != 2 {
		t.Fatal("unexpected ramp", width())
	}
}

func TestRejectBinlogFlagsBeforeSideEffects(t *testing.T) {
	for _, arg := range [][]string{{"--all"}, {"--resume-sql"}, {"--path", t.TempDir()}, {"ordinary"}, {"--configure"}} {
		args := append([]string{"backup", "--binlogs"}, arg...)
		if err := Run(t.Context(), args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "--binlogs alone") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
