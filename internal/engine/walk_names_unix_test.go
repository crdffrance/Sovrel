//go:build !windows

package engine

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDirectoryOpenAfterReplacement(t *testing.T) {
	for _, prefix := range []string{"", strings.Repeat("a/", 32)} {
		for _, replacement := range []string{"fifo", "directory", "escape"} {
			depth := "shallow"
			if prefix != "" {
				depth = "deep"
			}
			t.Run(depth+"/"+replacement, func(t *testing.T) {
				base := t.TempDir()
				source := filepath.Join(base, "source")
				rel := prefix + "folder"
				target := filepath.Join(source, rel)
				write(t, filepath.Join(target, "file"), nil)
				root, err := os.OpenRoot(source)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				info, err := root.Lstat(rel)
				if err != nil {
					t.Fatal(err)
				}
				// Replace the directory after metadata lookup but before descent.
				// An escaping symlink leads to the very same inode, so identity
				// checks alone would not prevent traversing it.
				outside := filepath.Join(base, "outside")
				if err := os.Rename(target, outside); err != nil {
					t.Fatal(err)
				}
				switch replacement {
				case "fifo":
					err = unix.Mkfifo(target, 0600)
				case "directory":
					err = os.Mkdir(target, 0700)
				case "escape":
					err = os.Symlink(strings.Repeat("../", strings.Count(rel, "/")+1)+"outside", target)
				}
				if err != nil {
					t.Fatal(err)
				}
				s := sourceDirectoryFS{ctx: t.Context()}
				done := make(chan error, 1)
				reported := false
				go func() {
					done <- s.children(root, rel, info, func(path string, d fs.DirEntry, err error) error {
						reported = path == rel && d != nil && d.IsDir() && err != nil
						return err
					})
				}()
				select {
				case err := <-done:
					if !reported || err == nil || replacement == "directory" && !errors.Is(err, errSourceChanged) {
						t.Fatalf("replacement was not reported on the original directory: %v", err)
					}
				case <-time.After(2 * time.Second):
					// Release a regressed blocking reader without hanging the suite.
					if replacement == "fifo" {
						if fd, err := unix.Open(target, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0); err == nil {
							unix.Close(fd)
						}
					}
					t.Fatal("blocked opening replaced directory")
				}
			})
		}
	}
}
