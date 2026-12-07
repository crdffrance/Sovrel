package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	mathrand "math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type fixture struct {
	store  store.Store
	vault  *vault.Vault
	opt    model.Options
	source string
	job    model.Job
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	s, e := store.New(t.Context(), store.Config{LocalPath: filepath.Join(dir, "repo")})
	if e != nil {
		t.Fatal(e)
	}
	pub := filepath.Join(dir, "public")
	if e = vault.Keygen(filepath.Join(dir, "private"), pub); e != nil {
		t.Fatal(e)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	secret := filepath.Join(dir, "control")
	if e = os.WriteFile(secret, key, 0600); e != nil {
		t.Fatal(e)
	}
	v, e := vault.Init(t.Context(), s, filepath.Join(dir, "local"), secret, pub, false)
	if e != nil {
		t.Fatal(e)
	}
	source := filepath.Join(dir, "source")
	if e = os.Mkdir(source, 0700); e != nil {
		t.Fatal(e)
	}
	return &fixture{s, v, model.Options{Host: "host", CacheDir: filepath.Join(dir, "cache"), ExcludePaths: []string{secret}}, source, model.Job{Name: "files", Roots: []model.Root{{Name: "root", Path: source}}}}
}
func (f *fixture) backup(t *testing.T) (model.Snapshot, model.Stats) {
	t.Helper()
	sn, st, e := Backup(t.Context(), f.store, f.vault, f.opt, f.job)
	if e != nil {
		t.Fatal(e)
	}
	return sn, st
}
func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
}

func TestDedupFilterRebuildAndLinks(t *testing.T) {
	f := setup(t)
	r := &f.job.Roots[0]
	r.Include = []string{"Docs", "deep/**/keep.txt"}
	r.Exclude = []string{"**/#recycle", "**/*.tmp"}
	payload := bytes.Repeat([]byte("incremental backup\n"), 1000)
	write(t, filepath.Join(f.source, "Docs", "one"), payload)
	write(t, filepath.Join(f.source, "Docs", "#recycle", "lost"), payload)
	write(t, filepath.Join(f.source, "other"), payload)
	write(t, filepath.Join(f.source, "deep", "a", "b", "keep.txt"), payload)
	write(t, filepath.Join(f.source, "deep", "a", "b", "lost.txt"), payload)
	if e := os.Link(f.opt.ExcludePaths[0], filepath.Join(f.source, "Docs", "secret-alias")); e != nil {
		t.Fatal(e)
	}
	if e := os.Link(filepath.Join(f.source, "Docs", "one"), filepath.Join(f.source, "Docs", "two")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink("/outside", filepath.Join(f.source, "Docs", "link")); e != nil {
		t.Fatal(e)
	}
	var dry bytes.Buffer
	if e := Preview(t.Context(), f.opt, f.job, &dry); e != nil {
		t.Fatal(e)
	}
	sn, st := f.backup(t)
	if st.NewBytes != int64(len(payload)) || st.SavedBytes == 0 || st.VerifiedBytes == 0 {
		t.Fatal(st)
	}
	paths := []string{}
	for _, it := range sn.Entries {
		paths = append(paths, it.Path)
		if !strings.Contains(dry.String(), "include\t"+it.Path+"\n") {
			t.Fatal("preview mismatch", it.Path)
		}
		if it.Path == "root/Docs/two" && (it.Kind != "hardlink" || it.Target != "root/Docs/one") {
			t.Fatalf("invalid link %+v", it)
		}
	}
	want := []string{"root", "root/Docs", "root/Docs/link", "root/Docs/one", "root/Docs/two", "root/deep", "root/deep/a", "root/deep/a/b", "root/deep/a/b/keep.txt"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths:\n%v\nwant:\n%v", paths, want)
	}
	_, warm := f.backup(t)
	if warm.ReadBytes != 0 || warm.UploadedBytes != 0 {
		t.Fatal(warm)
	}
	f.opt.CacheDir = filepath.Join(t.TempDir(), "fresh")
	f.opt.Compression = "off"
	_, cold := f.backup(t)
	if cold.ReadBytes == 0 || cold.UploadedBytes != 0 {
		t.Fatal(cold)
	}
	packKeys, e := f.store.List(t.Context(), "packs/")
	if e != nil || len(packKeys) != 1 {
		t.Fatal(packKeys, e)
	}
	chunks, e := ReadPack(t.Context(), f.store, f.vault, strings.TrimPrefix(packKeys[0], "packs/"))
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(chunks[f.vault.ID("chunk", payload)], payload) {
		t.Fatal("wrong pack data")
	}
	got, e := ReadSnapshot(t.Context(), f.store, f.vault, sn.ID)
	if e != nil || !reflect.DeepEqual(got, sn) {
		t.Fatal("invalid snapshot roundtrip", e)
	}
}

type corruptRead struct{ store.Store }

func (c corruptRead) Get(ctx context.Context, key string) ([]byte, error) {
	data, e := c.Store.Get(ctx, key)
	if strings.HasPrefix(key, "packs/") && e == nil {
		data[len(data)-1] ^= 1
	}
	return data, e
}
func TestRejectBrokenReadbackAndReplayOrphan(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "x"), []byte("body"))
	if _, _, e := Backup(t.Context(), corruptRead{f.store}, f.vault, f.opt, f.job); e == nil {
		t.Fatal("bad readback accepted")
	}
	keys, e := f.store.List(t.Context(), "commits/")
	if e != nil || len(keys) != 0 {
		t.Fatal(keys, e)
	}
	keys, e = f.store.List(t.Context(), "packs/")
	if e != nil || len(keys) != 1 {
		t.Fatal(keys, e)
	}
	_, resumed := f.backup(t)
	if resumed.UploadedBytes != 0 {
		t.Fatal("orphan content uploaded again", resumed)
	}
}
func TestDatabaseFailureAndMissingMount(t *testing.T) {
	f := setup(t)
	f.job.Roots = nil
	f.job.Database = &model.Database{Name: "db"}
	f.opt.Dump = func(ctx context.Context, j model.Job, consume func(io.Reader) error) error {
		if e := consume(strings.NewReader("half a dump")); e != nil {
			return e
		}
		return errors.New("db process failed")
	}
	if _, _, e := Backup(t.Context(), f.store, f.vault, f.opt, f.job); e == nil {
		t.Fatal("failed dump accepted")
	}
	f.job.Database = nil
	f.job.Roots = []model.Root{{Name: "mounted", Path: f.source, Marker: "mounted.txt"}}
	if _, _, e := Backup(t.Context(), f.store, f.vault, f.opt, f.job); e == nil {
		t.Fatal("unmounted source accepted")
	}
	keys, e := f.store.List(t.Context(), "commits/")
	if e != nil || len(keys) != 0 {
		t.Fatal(keys, e)
	}
}

func TestBoundedCDCInsertion(t *testing.T) {
	f := setup(t)
	data := make([]byte, 32<<20)
	if _, e := mathrand.New(mathrand.NewSource(42)).Read(data); e != nil {
		t.Fatal(e)
	}
	name := filepath.Join(f.source, "large")
	write(t, name, data)
	a, first := f.backup(t)
	if first.SavedBytes != 0 {
		t.Fatal("unexpected random data compression", first)
	}
	write(t, name, append([]byte("changed prefix"), data...))
	b, second := f.backup(t)
	find := func(s model.Snapshot) []string { return s.Entries[len(s.Entries)-1].Chunks }
	one, two := find(a), find(b)
	if len(one) < 4 || len(two) < 4 || second.NewBytes >= 8<<20 || slices.Equal(one, two) {
		t.Fatal(first, second, len(one), len(two))
	}
}

func TestSourceReplacedBetweenScanAndOpen(t *testing.T) {
	dir := t.TempDir()
	name := "document"
	p := filepath.Join(dir, name)
	write(t, p, []byte("original"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the old inode alive while replacing the pathname with a new one
	// of the same size, so size alone is insufficient to identify the change.
	if err = os.Rename(p, p+".previous"); err != nil {
		t.Fatal(err)
	}
	write(t, p, []byte("modified"))
	f := setup(t)
	b := writer{ctx: t.Context(), v: f.vault, opt: f.opt}
	_, err = b.regular(sourceItem{Entry: model.Entry{Path: name, Kind: "file", Size: info.Size()}, Info: info, Root: root, Rel: name, Abs: p, Cautious: true})
	if err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("expected source replacement error, got %v", err)
	}
}
