package maint

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestSkippedNamesLossless(t *testing.T) {
	// Split a multibyte character, exceed the prefix cap, and reset mid-tree.
	names := []string{"aaa/étude", "aaa/êcole", strings.Repeat("x", 515) + "α", strings.Repeat("x", 515) + "β", "z"}
	for split := 0; split <= len(names); split++ {
		out := map[string]*model.Entry{}
		for i, group := range [][]string{names[:split], names[split:]} {
			var b skippedNames
			var previous string
			for _, name := range group {
				b = b.add(previous, name)
				previous = name
			}
			e := &model.Entry{Kind: "file", Size: int64(i)}
			b.restore(out, e)
			for _, name := range group {
				if out[name] != e {
					t.Fatalf("wrong page for %q", name)
				}
			}
		}
		if len(out) != len(names) {
			t.Fatal("name loss")
		}
	}
}

func TestDenseRestoreLossless(t *testing.T) {
	r := setup(t)
	d := &denseTree{folders: map[string]*denseFolder{}}
	entries := map[string]*model.Entry{}
	add := func(e model.Entry) {
		t.Helper()
		if !d.add(&e, entries) {
			t.Fatal(e.Path)
		}
	}
	add(model.Entry{Path: "top", Kind: "dir"})
	add(model.Entry{Path: "top/group", Kind: "dir"})
	// This models a Linux manifest even on Windows, where os.Getuid
	// and os.Getgid both return -1.
	a := r.file("top/group/a", "payload")
	a.UID, a.GID = 1001, 2002
	a.PackRefs = []uint32{1042}
	a.Mode = 0400
	a.Mtime = time.Unix(-15, 999999999).UTC()
	add(a)
	b := r.file("top/group/ß", "other")
	b.UID, b.GID = 0, 0
	b.PackRefs = []uint32{0}
	add(b)
	for _, change := range []func(*model.Entry){
		func(e *model.Entry) { e.Path = a.Path },
		func(e *model.Entry) { e.Path = b.Path },
		func(e *model.Entry) { e.Path = "top/group/../wrong" },
		func(e *model.Entry) { e.Path = "top/group/ß/x" },
		func(e *model.Entry) { e.Path = "top/group/😀"; e.Kind = "dir"; e.Chunks = nil },
		func(e *model.Entry) { e.Path = "top/z/file" },
		func(e *model.Entry) { e.Kind = "symlink"; e.Target = "a" },
		func(e *model.Entry) { e.Kind = "hardlink"; e.Target = a.Path },
		func(e *model.Entry) { e.Mode = 0200 },
		func(e *model.Entry) { e.Size = maxDenseFile + 1 },
		func(e *model.Entry) { e.Attributes = map[string][]byte{"user.note": []byte("keep")} },
		func(e *model.Entry) { e.Chunks = []string{strings.Repeat("G", 64)} },
		func(e *model.Entry) { e.PackRefs = nil },
		func(e *model.Entry) { e.UID = -1 },
		func(e *model.Entry) { e.Mtime = e.Mtime.In(time.FixedZone("zone", 3600)) },
	} {
		c := b
		c.Path = "top/group/🌍"
		change(&c)
		if d.add(&c, entries) {
			t.Fatalf("expected fallback for %+v", c)
		}
	}
	c := &catalog{chunks: map[string]location{a.Chunks[0]: {"a", a.Size}, b.Chunks[0]: {"b", b.Size}}}
	if !d.matches(t.Context(), c) {
		t.Fatal("valid catalog rejected")
	}
	c.chunks[b.Chunks[0]] = location{"b", b.Size + 1}
	if d.matches(t.Context(), c) {
		t.Fatal("bad size")
	}
	delete(c.chunks, b.Chunks[0])
	if d.matches(t.Context(), c) {
		t.Fatal("missing chunk")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if d.expand(ctx, entries) == nil {
		t.Fatal("ignored cancellation")
	}
	if err := d.expand(t.Context(), entries); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(entries[a.Path], &a) || !reflect.DeepEqual(entries[b.Path], &b) || len(entries) != 4 || d.count != 0 {
		t.Fatal("lossy expansion")
	}
}

func TestPagedRestoreSkippedPrefix(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprint(duplicate), func(t *testing.T) {
			r := setup(t)
			first := r.file("aa", "a")
			last := r.file("ab", "b")
			first.PackRefs = []uint32{0}
			last.PackRefs = []uint32{0}
			link := model.Entry{Path: "zz", Kind: "hardlink", Target: "ab"}
			if duplicate {
				link = first
			}
			id := pagedRestorePoint(t, r, []string{r.chunks(t, "a", "b")}, []model.Entry{first, last}, []model.Entry{link})
			_, entries, err := readRestoreTree(t.Context(), r.s, r.v, id, 2, true, restoreMatcher([]string{"zz"}))
			if duplicate {
				if err == nil {
					t.Fatal("cross-page duplicate accepted")
				}
			} else if err != nil || entries["ab"] == nil || entries["ab"].Chunks[0] != last.Chunks[0] || entries["aa"] != nil {
				t.Fatalf("wrong selected link target: %v", err)
			}
		})
	}
}
