package maint

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestRestoreDestinationPublication(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := checkRestorePublication(root, root.Link); err != nil {
		t.Fatal(err)
	}
	err = checkRestorePublication(root, func(_, _ string) error { return errors.ErrUnsupported })
	if !errors.Is(err, errors.ErrUnsupported) || !strings.Contains(err.Error(), "hard links") {
		t.Fatal("unclear failure on a destination without hard links", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("left probe files", files, err)
	}

	// A file that appears between creation of the probe and link must
	// neither be overwritten nor be removed by probe cleanup.
	var other string
	err = checkRestorePublication(root, func(name, alias string) error {
		other = alias
		if err := root.WriteFile(alias, []byte("unrelated"), 0600); err != nil {
			t.Fatal(err)
		}
		return root.Link(name, alias)
	})
	if !errors.Is(err, os.ErrExist) {
		t.Fatal("unexpected collision result", err)
	}
	if got, err := root.ReadFile(other); err != nil || string(got) != "unrelated" {
		t.Fatal("changed another file", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatal("leaked probe files after a collision", files, err)
	}
}

func TestRestoreDestinationSpaceBeforeTransfer(t *testing.T) {
	r := setup(t)
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	entry := model.Entry{Path: "a", Kind: "file", Size: 1 << 61}
	_, err = prepareRestore(t.Context(), root, dir, r.v, model.Snapshot{ID: strings.Repeat("a", 64)}, "", []string{"a"},
		map[string]string{"a": "a"}, map[string]*model.Entry{"a": &entry}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "insufficient free space") {
		t.Fatal("missing space check", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("preflight left an unusable restore", files, err)
	}
}

type fullRestoreDisk struct {
	*os.File
	left int
}

func (d *fullRestoreDisk) Write(b []byte) (int, error) {
	n, err := d.File.Write(b[:min(len(b), d.left)])
	d.left -= n
	if err == nil && n < len(b) {
		err = &os.PathError{Op: "write", Path: d.Name(), Err: syscall.ENOSPC}
	}
	return n, err
}

// Inject an out-of-space write halfway through the second pack. Resume with
// the normal public API, checking that only the incomplete pack is fetched.
func TestRestoreDiskFullResume(t *testing.T) {
	r := setup(t)
	ctx := t.Context()
	prefix, suffix := strings.Repeat("a", 8192), strings.Repeat("b", 8192)
	first, last := r.chunks(t, prefix), r.chunks(t, suffix)
	entry := r.file("report", prefix)
	entry.Chunks = append(entry.Chunks, r.v.ID("chunk", []byte(suffix)))
	entry.Size += int64(len(suffix))
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{entry})
	c, err := readCatalog(ctx, r.s, r.v, 1)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	state, err := prepareRestore(ctx, root, dir, r.v, model.Snapshot{ID: id}, "", []string{entry.Path},
		map[string]string{entry.Path: entry.Path}, map[string]*model.Entry{entry.Path: &entry}, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer state.close()
	reader := newBlockReader(r.s, r.v, c, 1)
	stage, err := state.stage(ctx, reader, entry.Path, entry)
	if err != nil {
		t.Fatal(err)
	}
	out, err := root.OpenFile(stage.name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	writer := &fullRestoreDisk{File: out, left: len(prefix) + len(suffix)/2}
	err = state.write(ctx, reader, writer, stage, entry.Path, entry, startRestoreProgress(nil, 1, entry.Size))
	if closeErr := out.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	state.close()
	if !errors.Is(err, syscall.ENOSPC) || !stage.keep || !HasRestoreMarker(dir) {
		t.Fatal("out-of-space restore lost its progress", err, stage.keep)
	}
	if _, err := root.Lstat(entry.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published incomplete file", err)
	}
	counts := countingPackStore{r.s, map[string]int{}}
	if err := Restore(ctx, counts, r.v, id, "", dir, 1); err != nil {
		t.Fatal(err)
	}
	if counts.reads[first] != 0 || counts.reads[last] != 1 {
		t.Fatal("unexpected resume reads", counts.reads)
	}
	got, err := os.ReadFile(filepath.Join(dir, entry.Path))
	if err != nil || sha256.Sum256(got) != sha256.Sum256([]byte(prefix+suffix)) {
		t.Fatal("resumed file changed", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 || HasRestoreMarker(dir) {
		t.Fatal("restore left temporary files", files, err)
	}
}
