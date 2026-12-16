package maint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"strings"
	"testing"
	"time"
)

func TestDrillAndColdRestore(t *testing.T) {
	r := setup(t)
	ctx := t.Context()
	cache := t.TempDir()
	const data = "CREATE TABLE t (id INTEGER);"
	job := model.Job{Name: "db", Database: &model.Database{Engine: "mariadb"}}
	snap, _, err := engine.Backup(ctx, r.s, r.v, model.Options{StreamManifest: true, CacheDir: cache, Host: "host", Dump: func(ctx context.Context, j model.Job, consume func(io.Reader, time.Time) error) error {
		return consume(strings.NewReader(data), time.Now())
	}}, job)
	if err != nil {
		t.Fatal(err)
	}
	unrelated := r.chunks(t, "other job")
	store := &metadataReads{Store: r.s, gets: map[string]int{}, lists: map[string]int{}}
	called := false
	importer := func(_ context.Context, engine string, f io.Reader) error {
		b, e := io.ReadAll(f)
		if e != nil || string(b) != data || engine != "mariadb" {
			t.Fatalf("import %q, %v", b, e)
		}
		called = true
		return nil
	}
	for _, fail := range []bool{false, true} {
		if fail {
			importer = func(context.Context, string, io.Reader) error { return errors.New("import failed") }
		}
		fresh := t.TempDir()
		err = RestoreDrill(ctx, store, r.v, fresh, "host", []model.Job{job}, 2, importer, nil)
		if (err != nil) != fail || !called {
			t.Fatal(err, called)
		}
		files, err := os.ReadDir(fresh)
		if err != nil || len(files) != 0 {
			t.Fatal(files, err)
		}
	}
	if store.lists["indexes/"] != 0 || store.gets["indexes/"+unrelated] != 0 {
		t.Fatal("read unrelated index")
	}
	// Simulate compaction by moving a chunk into a mixed replacement pack.
	r.chunks(t, data, "replacement")
	for _, id := range snap.Packs {
		for _, prefix := range []string{"indexes/", "packs/"} {
			if err := r.s.Delete(ctx, prefix+id); err != nil {
				t.Fatal(err)
			}
		}
	}
	dest := t.TempDir()
	if err := Restore(ctx, store, r.v, snap.ID, "", dest); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dest, "db.sql"))
	if err != nil || string(b) != data || store.lists["indexes/"] == 0 {
		t.Fatal("fallback after compaction", err)
	}
	r.commitSnapshot(t, model.Snapshot{Host: "host", Job: "db", Version: 1, Created: time.Now().Add(time.Hour), SkippedLockedFiles: 1})
	for _, tc := range []struct {
		jobs             []model.Job
		missing, partial bool
	}{
		{[]model.Job{job}, false, true},
		{[]model.Job{{Name: "absent"}}, true, false},
		{[]model.Job{job, {Name: "absent"}}, true, true},
	} {
		err := RestoreDrill(ctx, store, r.v, t.TempDir(), "host", tc.jobs, 1, nil, func(string, string, time.Duration) {
			t.Error("fell back to a previous complete point")
		})
		if errors.Is(err, ErrDrillPartial) != tc.partial || errors.Is(err, ErrDrillMissing) != tc.missing {
			t.Fatalf("unexpected result for %v: %v", tc.jobs, err)
		}
	}
}

func TestPagedBackupRetentionAndRecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("large manifest")
	}
	ctx := t.Context()
	r := setup(t)
	dir := t.TempDir()
	for i := range 8200 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%05d", i)), []byte("repeated"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	opt := model.Options{StreamManifest: true, Host: "pc", CacheDir: t.TempDir()}
	job := model.Job{Name: "docs", Roots: []model.Root{{Name: "root", Path: dir}}}
	snap, _, err := engine.Backup(ctx, r.s, r.v, opt, job)
	if err != nil || len(snap.Pages) != 2 || len(snap.Entries) != 0 {
		t.Fatal(err, len(snap.Pages))
	}
	if err := Prune(ctx, r.s, r.v, "pc", map[string]int{"docs": 7}, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := Verify(ctx, r.s, r.v, opt.CacheDir, 7, true); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := Restore(ctx, r.s, r.v, snap.ID, "root/file-08199", dest); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dest, "root", "file-08199"))
	if err != nil || string(b) != "repeated" {
		t.Fatal("wrong bytes", err)
	}
	if err := r.s.Delete(ctx, "pages/"+snap.Pages[0]); err != nil {
		t.Fatal(err)
	}
	if err := Verify(ctx, r.s, r.v, opt.CacheDir, 7, true); err == nil {
		t.Fatal("accepted missing manifest page")
	}
	if err := Prune(ctx, r.s, r.v, "pc", map[string]int{"docs": 7}, true, io.Discard); err == nil {
		t.Fatal("pruned after loss")
	}
}
