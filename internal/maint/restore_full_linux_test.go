package maint

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/model"
)

// Run only on a dedicated, empty 4 MiB tmpfs in the disposable test container.
// Leave a single page after preflight so the kernel returns a real short write.
func TestRestoreDiskFullVolume(t *testing.T) {
	if os.Getenv("SOVREL_TEST_RESTORE_TMPFS") != "1" {
		t.Skip("requires a disposable 4 MiB tmpfs")
	}
	const volume = "/sovrel-full-test"
	var fs unix.Statfs_t
	if err := unix.Statfs(volume, &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type != unix.TMPFS_MAGIC || uint64(fs.Bsize)*fs.Blocks != 4<<20 || fs.Bsize < 1 || fs.Bsize > 65536 {
		t.Fatal("expected a dedicated 4 MiB tmpfs")
	}
	if files, err := os.ReadDir(volume); err != nil || len(files) != 0 {
		t.Fatal("expected an empty tmpfs", err)
	}
	dir, err := os.MkdirTemp(volume, "restore-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	r := setup(t)
	body := strings.Repeat("data", 65536)
	r.chunks(t, body)
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("file", body)})
	reserve := filepath.Join(dir, "reserve")
	var once bool
	err = RestoreWithProgress(t.Context(), r.s, r.v, id, "", dir, "", func(p RestoreProgress) {
		if once || p.FilesTotal == 0 {
			return
		}
		once = true
		if err := unix.Statfs(dir, &fs); err != nil || fs.Bavail < 2 || fs.Bavail > fs.Blocks {
			t.Fatal("could not check free pages", err)
		}
		if err := os.WriteFile(reserve, make([]byte, uint64(fs.Bsize)*(fs.Bavail-1)), 0600); err != nil {
			t.Fatal(err)
		}
	}, 1)
	if !errors.Is(err, unix.ENOSPC) || !HasRestoreMarker(dir) {
		t.Fatal("expected a resumable ENOSPC failure", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "file")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published incomplete file", err)
	}
	if err := os.Remove(reserve); err != nil {
		t.Fatal(err)
	}
	if err := Restore(t.Context(), r.s, r.v, id, "", dir, 1); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "file"))
	if err != nil || sha256.Sum256(got) != sha256.Sum256([]byte(body)) {
		t.Fatal("file changed after ENOSPC and resume", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatal("unexpected contents after resume", files, err)
	}
}
