//go:build !windows

package engine

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestBackupDoesNotOpenNamedPipes(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "regular.txt"), []byte("backup data"))
	if err := unix.Mkfifo(filepath.Join(f.source, "running.pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	point, stats := f.backup(t)
	if stats.Files != 1 || point.OmittedEntries() != 0 {
		t.Fatalf("runtime pipes should be excluded and regular files backed up: %+v, %+v", point, stats)
	}
}

func TestBackupReadsAdvisoryLockedFilesAndContinuesPastUnreadableFolders(t *testing.T) {
	f := setup(t)
	file := filepath.Join(f.source, "données [1].txt")
	write(t, file, []byte("contents are readable while locked"))
	lock, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(f.source, "restricted 📁")
	write(t, filepath.Join(blocked, "hidden.txt"), []byte("restricted contents"))
	if os.Geteuid() != 0 {
		if err := os.Chmod(blocked, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(blocked, 0700)
	}
	point, stats := f.backup(t)
	if os.Geteuid() == 0 {
		if stats.Files != 2 || point.OmittedEntries() != 0 {
			t.Fatalf("readable files were skipped: %+v, %+v", point, stats)
		}
		return
	}
	if stats.Files != 1 || point.SkippedLockedFiles != 0 || point.SkippedSourceEntries != 1 ||
		len(point.SkippedSourcePaths) != 1 || point.SkippedSourcePaths[0] != "root/restricted 📁" {
		t.Fatalf("expected the readable file and one reported directory omission: %+v, %+v", point, stats)
	}
}
