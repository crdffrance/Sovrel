package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestWatchDuringDowntime(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "watch")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	// Canonical paths also exercise macOS temporary folders below /private.
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Jobs: []model.Job{{Name: "watch", Roots: []model.Root{{Path: root}}}}}
	before := sourceCursor(watchRoots(c))
	if os.Getenv("SOVREL_REQUIRE_CURSOR") == "1" && before == "" {
		t.Fatal("native change journal unavailable")
	}
	for _, input := range []string{"", "new-file"} {
		if input != "" {
			if err := os.WriteFile(filepath.Join(root, input), []byte("written during downtime"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		cursor := before
		if input == "" {
			cursor = "unknown:0"
		}
		out := make(chan struct{}, 1)
		go func() {
			defer close(done)
			watchWithRecovery(ctx, c, filepath.Join(dir, "config.yaml"), out, newRunLog(io.Discard), cursor, true)
		}()
		select {
		case <-out:
		case <-time.After(7 * time.Second):
			t.Errorf("missed offline change (native cursor %v)", before != "")
		}
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("watcher did not stop")
		}
	}
	if runtime.GOOS == "windows" && before != "" && before == sourceCursor(watchRoots(c)) {
		t.Fatal("USN unchanged after a write")
	}
}

func TestWatchSelectedPaths(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "docs", "first.txt")
	folder := filepath.Join(dir, "photos")
	c := Config{Jobs: []model.Job{{Roots: []model.Root{{Path: dir}}}}}
	watch := []string{file, folder}
	if validateWatchPaths(c, watch) != nil || validateWatchPaths(c, []string{dir + "-outside"}) == nil {
		t.Fatal("watch scope")
	}
	for _, p := range []string{file, dir, filepath.Dir(file), folder, filepath.Join(folder, "nested", "image.jpg")} {
		if !watchMatches(watch, p) {
			t.Fatal("missed", p)
		}
	}
	if watchMatches(watch, file+".bak") || watchMatches(watch, folder+"-old") || !watchMatches(nil, file) {
		t.Fatal("unexpected match")
	}
}

func TestRegisterTreeBounded(t *testing.T) {
	dir := t.TempDir()
	skip := filepath.Join(dir, "skip")
	sub := filepath.Join(dir, "sub")
	for _, d := range []string{skip, sub, filepath.Join(sub, "nested")} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 520 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(sub, filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
	}
	var paths []string
	if err := registerTree(t.Context(), dir, func(p string) bool { return p == skip }, func(p string) error { paths = append(paths, p); return nil }); err != nil || len(paths) != 3 || paths[0] != dir || paths[1] != sub {
		t.Fatal(paths, err)
	}
	if err := registerTree(t.Context(), dir, func(string) bool { return false }, func(string) error { return os.ErrPermission }); err != os.ErrPermission {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := registerTree(ctx, dir, func(string) bool { return false }, func(string) error { cancel(); return nil }); err != context.Canceled {
		t.Fatal(err)
	}
}
