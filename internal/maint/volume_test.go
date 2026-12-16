package maint

import (
	"errors"
	"io"
	"os"
	"sovrel.local/sovrel/internal/model"
	"syscall"
	"testing"
)

func TestReadOnlyVolume(t *testing.T) {
	r := setup(t)
	r.chunks(t, "first")
	last := r.chunks(t, "end")
	e := r.file("début", "first")
	e.Chunks = append(e.Chunks, r.v.ID("chunk", []byte("end")))
	e.Size += 3
	id := r.snapshot(t, "nas", "docs", 1, []model.Entry{e, {Path: "link", Kind: "hardlink", Target: e.Path}, {Path: "hidden", Kind: "symlink", Target: "../host"}})
	ctx := t.Context()
	vol, err := OpenVolume(ctx, r.s, r.v, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = vol.Stat(ctx, "hidden"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("symlink exposed")
	}
	for _, name := range []string{"début", "link"} {
		f, err := vol.OpenFile(ctx, name, os.O_RDONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, e := f.Write([]byte("no")); !errors.Is(e, os.ErrPermission) {
			t.Fatal(e)
		}
		if _, e := f.Seek(3, io.SeekStart); e != nil {
			t.Fatal(e)
		}
		if _, e := f.Seek(-4, io.SeekCurrent); e == nil {
			t.Fatal("negative position")
		}
		b, e := io.ReadAll(f)
		f.Close()
		if e != nil || string(b) != "stend" {
			t.Fatal(e, string(b))
		}
	}
	vol, err = OpenVolume(ctx, interruptedRead{r.s, "packs/" + last}, r.v, id)
	if err != nil {
		t.Fatal(err)
	}
	f, err := vol.OpenFile(ctx, "link", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if !errors.Is(err, syscall.ECONNRESET) || string(b) != "first" {
		t.Fatal("unverified bytes", b, err)
	}
}
