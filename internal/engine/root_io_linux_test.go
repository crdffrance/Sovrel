package engine

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestAnchoredReadAndReplacements(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		d := t.TempDir()
		if err := os.Mkdir(filepath.Join(d, "child"), 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(d, "child", "one")
		write(t, path, []byte("original"))
		root, err := os.OpenRoot(d)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		anchor := pinSource(root)
		if anchor == nil {
			t.Fatal("missing root descriptor")
		}
		defer anchor.close()
		anchor.disabled.Store(fallback)
		info, err := root.Lstat("child/one")
		if err != nil {
			t.Fatal(err)
		}
		i := sourceItem{Root: root, Rel: "child/one", Info: info, anchor: anchor}
		i.Entry.Size = info.Size()
		data, raw, readErr := i.readAnchored(t.Context(), stamp(info))
		if readErr != nil || raw && (fallback || string(data) != "original") {
			t.Fatalf("raw=%v data=%q err=%v", raw, data, readErr)
		}
		reject := func() {
			t.Helper()
			if _, handled, e := i.readAnchored(t.Context(), stamp(info)); raw && (!handled || e == nil) {
				t.Fatal("unsafe raw read", i.Rel, e)
			}
		}
		f, err := openChecked(t.Context(), i, stamp(info))
		if err != nil {
			t.Fatal(err)
		}
		if err = checkRead(i, f, stamp(info), 8); err != nil {
			t.Fatal(err)
		}
		if err = os.Rename(path, path+"-old"); err != nil {
			t.Fatal(err)
		}
		write(t, path, []byte("replaced"))
		reject()
		if !errors.Is(checkRead(i, f, stamp(info), 8), errSourceChanged) {
			t.Fatal("same-size replacement accepted")
		}
		f.Close()
		if err = os.Rename(filepath.Join(d, "child"), filepath.Join(d, "moved")); err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(t.TempDir(), filepath.Join(d, "child")); err != nil {
			t.Fatal(err)
		}
		reject()
		if file, e := i.openForRead(); e == nil {
			file.Close()
			t.Fatal("redirected parent accepted")
		}
		i.Rel = "moved/fifo"
		if err := unix.Mkfifo(filepath.Join(d, i.Rel), 0600); err != nil {
			t.Fatal(err)
		}
		reject()
		if f, e := openChecked(t.Context(), i, stamp(info)); e == nil {
			f.Close()
			t.Fatal("FIFO accepted")
		}
	}
}
