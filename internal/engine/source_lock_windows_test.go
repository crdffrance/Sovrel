package engine

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/model"
)

func lockSourceFile(t *testing.T, name string) func() {
	t.Helper()
	file, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := filelock.Lock(file); err != nil {
		file.Close()
		t.Fatal(err)
	}
	unlock := func() {
		if file == nil {
			return
		}
		if err := filelock.Unlock(file); err != nil {
			t.Error(err)
		}
		file.Close()
		file = nil
	}
	t.Cleanup(unlock)
	return unlock
}

func TestWindowsBackupLockedSourceDirectory(t *testing.T) {
	f := setup(t)
	directory := filepath.Join(f.source, "données 📁 [locked]")
	write(t, filepath.Join(directory, "inside.txt"), []byte("locked folder content"))
	write(t, filepath.Join(f.source, "sibling.txt"), []byte("regular backup data"))
	name, err := windows.UTF16PtrFromString(directory)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if handle != windows.InvalidHandle {
			_ = windows.CloseHandle(handle)
		}
	})
	partial, stats := f.backup(t)
	if stats.Files != 1 || partial.SkippedLockedFiles != 1 ||
		!slices.Equal(partial.SkippedLockedPaths, []string{"root/données 📁 [locked]"}) ||
		!slices.ContainsFunc(partial.Entries, func(e model.Entry) bool { return e.Path == "root/sibling.txt" }) {
		t.Fatalf("expected the sibling file and a reported directory lock: %+v, %+v", partial, stats)
	}
	f.opt.StrictLockedFiles = true
	if _, _, err := Backup(t.Context(), f.store, f.vault, f.opt, f.job); !errors.Is(err, ErrSourceFileLocked) {
		t.Fatalf("strict mode ignored a directory lock: %v", err)
	}
	if err := windows.CloseHandle(handle); err != nil {
		t.Fatal(err)
	}
	handle = windows.InvalidHandle
	complete, stats := f.backup(t)
	if complete.OmittedEntries() != 0 || stats.Files != 2 {
		t.Fatalf("backup after releasing the directory lock: %+v, %+v", complete, stats)
	}
}

func TestWindowsBackupLockedSourceFiles(t *testing.T) {
	f := setup(t)
	lock := filepath.Join(f.source, ".codex", ".sqlite-maintenance.lock")
	keep := filepath.Join(f.source, "project.lock")
	write(t, lock, []byte("runtime lock"))
	write(t, keep, []byte("project dependencies"))
	lockSourceFile(t, lock)

	var preview bytes.Buffer
	if err := Preview(t.Context(), f.opt, f.job, &preview); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preview.String(), "exclude\troot/.codex/.sqlite-maintenance.lock") ||
		!strings.Contains(preview.String(), "include\troot/project.lock") {
		t.Fatalf("unexpected source selection:\n%s", preview.String())
	}
	var warning string
	f.opt.Warning = func(message string) { warning = message }
	unlocked, _ := f.backup(t)
	if !strings.Contains(warning, "root/.codex/.sqlite-maintenance.lock") {
		t.Fatalf("runtime exclusion is missing from the backup log: %q", warning)
	}
	if !slices.ContainsFunc(unlocked.Entries, func(e model.Entry) bool { return e.Path == "root/project.lock" }) ||
		slices.ContainsFunc(unlocked.Entries, func(e model.Entry) bool { return strings.HasSuffix(e.Path, ".sqlite-maintenance.lock") }) {
		t.Fatalf("unexpected backup contents: %+v", unlocked.Entries)
	}

	// This unrelated .lock file is real backup data. Force a fresh read so the
	// failure tests byte-range locking even if the existing cache could reuse it.
	f.job.Roots[0].Cautious = true
	write(t, filepath.Join(f.source, "readable.txt"), []byte("still backed up"))
	unlock := lockSourceFile(t, keep)
	partial, stats := f.backup(t)
	if stats.Files != 1 || partial.SkippedLockedFiles != 1 || !slices.Equal(partial.SkippedLockedPaths, []string{"root/project.lock"}) ||
		!slices.ContainsFunc(partial.Entries, func(e model.Entry) bool { return e.Path == "root/readable.txt" }) {
		t.Fatalf("default policy should save the other files and report the lock: %+v, %+v", partial, stats)
	}
	f.opt.StrictLockedFiles = true
	if _, _, err := Backup(t.Context(), f.store, f.vault, f.opt, f.job); !errors.Is(err, ErrSourceFileLocked) || !strings.Contains(err.Error(), "project.lock") {
		t.Fatalf("expected a source lock error naming project.lock, got %v", err)
	}
	if points, err := ListSnapshots(t.Context(), f.store, f.vault); err != nil || len(points) != 2 {
		t.Fatalf("the explicit strict option should not publish another snapshot: %v, %v", points, err)
	}
	unlock()
	f.backup(t)
}

func TestWindowsSourceLockRetry(t *testing.T) {
	name := filepath.Join(t.TempDir(), "source.txt")
	write(t, name, []byte("contents"))
	unlock := lockSourceFile(t, name)
	file, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var buf [8]byte
	attempts := 0
	n, err := retrySourceLock(t.Context(), func() (int, error) {
		attempts++
		n, err := file.Read(buf[:])
		if attempts == 1 {
			if !isSourceFileLock(err) {
				t.Fatalf("expected the first read to see a byte-range lock, got %v", err)
			}
			unlock()
		}
		return n, err
	})
	if err != nil || attempts != 2 || string(buf[:n]) != "contents" {
		t.Fatalf("retry returned %q after %d attempts: %v", buf[:n], attempts, err)
	}
}

func TestChangedFileLockedOnRetry(t *testing.T) {
	for _, strict := range []bool{false, true} {
		f := setup(t)
		file := filepath.Join(f.source, "locked.txt")
		write(t, file, []byte("original"))
		changed := false
		f.opt.StrictLockedFiles = strict
		f.opt.Progress = func(st model.Stats) {
			if st.CurrentPath == "root/locked.txt" && !changed {
				changed = true
				write(t, file, []byte("replacement"))
			}
		}
		f.opt.Info = func(msg string) {
			if strings.HasPrefix(msg, "Retrying") {
				lockSourceFile(t, file)
			}
		}
		point, _, err := Backup(t.Context(), f.store, f.vault, f.opt, f.job)
		if strict {
			if !errors.Is(err, ErrSourceFileLocked) || point.ID != "" {
				t.Fatal("expected a strict lock failure", err)
			}
		} else if err != nil || point.SkippedLockedFiles != 1 || point.SkippedSourceEntries != 0 {
			t.Fatalf("unexpected omission: %+v %v", point, err)
		}
	}
}
