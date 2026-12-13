//go:build !windows

package update

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestAutomaticPolicyOpenRejectsSymlinkAndDoesNotBlockOnFIFO(t *testing.T) {
	dir := t.TempDir()
	actual := filepath.Join(dir, "actual")
	if err := os.WriteFile(actual, []byte("stable"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(actual, link); err != nil {
		t.Fatal(err)
	}
	if file, err := openAutomaticPolicy(link); err == nil {
		file.Close()
		t.Fatal("automatic policy open followed a symbolic link")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		file, err := openAutomaticPolicy(fifo)
		if file != nil {
			_ = file.Close()
		}
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("opening a changed policy path blocked on a FIFO")
	}
}
