//go:build !windows

package engine

import (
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
