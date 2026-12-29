package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

// Seed both index formats, including an overlapping legacy and dense ID.
func seedRetired(t *testing.T, f *fixture, count int) {
	t.Helper()
	c, err := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	if _, err = c.tx.Exec(`WITH RECURSIVE seq(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM seq WHERE x<?)
 INSERT INTO packs SELECT printf('%064x',x) FROM seq`, count); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"INSERT INTO chunks SELECT id,id FROM packs WHERE id LIKE '00000000000000000000000000000000%'",
		"INSERT INTO pack_keys(pack) SELECT id FROM packs WHERE id LIKE '00000000000000000000000000000000%'",
		"INSERT INTO packed SELECT unhex(pack),n FROM pack_keys WHERE pack LIKE '00000000000000000000000000000000%'",
	} {
		if _, err = c.tx.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err = c.tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestRetireCheckpointAndResume(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	s := &indexBenchStore{objects: map[string][]byte{}}
	f.store = s
	for i := 0; i <= deferIndexThreshold; i++ {
		data := []byte(fmt.Sprintf("valid pack %d", i))
		_, err := WritePack(ctx, s, f.vault, map[string][]byte{f.vault.ID("chunk", data): data})
		if err != nil {
			t.Fatal(err)
		}
	}
	const count = retirementPackLimit + 512
	seedRetired(t, f, count)
	initialReads := s.indexGets
	counts := func(want int) {
		t.Helper()
		// Reading through a new connection after cancellation must show no
		// dangling pack IDs or half-deleted mappings in either representation.
		name := filepath.Join(f.opt.CacheDir, "repo-"+f.vault.ID("cache-dir", []byte(f.vault.Fingerprint())), "index.db")
		// database/sql can still be rolling back the cancelled transaction.
		// Allow the same bounded lock wait as the next cache writer.
		db, err := sql.Open("sqlite", cacheURI(name, "mode=ro&_pragma=busy_timeout(3000)"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, q := range []string{"SELECT count(*) FROM packs WHERE id LIKE '00000000000000000000000000000000%'", "SELECT count(*) FROM chunks WHERE pack LIKE '00000000000000000000000000000000%'", "SELECT count(*) FROM pack_keys", "SELECT count(*) FROM packed"} {
			var n int
			if err := db.QueryRow(q).Scan(&n); err != nil || n != want {
				t.Fatalf("%s: got %d, want %d, err=%v", q, n, want, err)
			}
		}
	}
	counts(count)
	stopped, cancel := context.WithCancel(ctx)
	defer cancel()
	var first int
	opt := f.opt
	opt.CacheCleanupProgress = func(done, total int) {
		if total != count {
			t.Fatal(total)
		}
		if done > 0 {
			first = done
			cancel()
		}
	}
	c, err := openCache(stopped, s, f.vault, opt, &model.Stats{})
	if c != nil {
		c.close()
	}
	if !errors.Is(err, context.Canceled) || first <= 0 || first >= count {
		t.Fatal(first, err)
	}
	counts(count - first)
	var progress [][2]int
	opt.CacheCleanupProgress = func(done, total int) { progress = append(progress, [2]int{done, total}) }
	c, err = openCache(ctx, s, f.vault, opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	c.close()
	n := count - first
	// A slow machine can reach the time limit before the pack limit.
	// Every intermediate checkpoint must advance within the same remainder.
	if len(progress) < 2 || progress[0] != [2]int{0, n} || progress[len(progress)-1] != [2]int{n, n} {
		t.Fatalf("incomplete resume for %d packs: %v", n, progress)
	}
	for i := 1; i < len(progress); i++ {
		step := progress[i][0] - progress[i-1][0]
		if progress[i][1] != n || step <= 0 || step > retirementPackLimit {
			t.Fatalf("invalid resume checkpoint %d: %v", i, progress)
		}
	}
	counts(0)
	if s.indexGets != initialReads {
		t.Fatal("lost a live pack during cleanup", s.indexGets)
	}
}

func TestRetireRebuildReauthenticatesSurvivors(t *testing.T) {
	f := setup(t)
	s := &indexBenchStore{objects: map[string][]byte{}}
	f.store = s
	write(t, filepath.Join(f.source, "note"), []byte("live"))
	old, _ := f.backup(t)
	seedRetired(t, f, 1100)
	indexes, err := s.List(t.Context(), "indexes/")
	if err != nil || len(indexes) != 1 {
		t.Fatal(err, indexes)
	}
	data := s.objects[indexes[0]]
	data[len(data)-1] ^= 1
	var seen [][2]int
	f.opt.CacheCleanupProgress = func(done, total int) { seen = append(seen, [2]int{done, total}) }
	_, _, err = Backup(t.Context(), s, f.vault, f.opt, f.job)
	if err == nil || !slices.Equal(seen, [][2]int{{0, 1100}, {1100, 1100}}) {
		t.Fatal(err, seen)
	}
	points, err := ListSnapshots(t.Context(), s, f.vault)
	if err != nil || len(points) != 1 || points[0].ID != old.ID {
		t.Fatal(err, points)
	}
	data[len(data)-1] ^= 1
	_, st := f.backup(t)
	if st.ReusedBytes != 4 || st.UploadedBytes != 0 || len(seen) != 2 {
		t.Fatal(st, seen)
	}
}

func TestRetireEmptyListingPreservesCache(t *testing.T) {
	f := setup(t)
	s := &indexBenchStore{objects: map[string][]byte{}}
	f.store = s
	write(t, filepath.Join(f.source, "note"), []byte("live"))
	f.backup(t)
	before := s.objects
	s.objects = map[string][]byte{}
	f.opt.CacheCleanupProgress = func(int, int) { t.Fatal("unexpected cleanup") }
	_, _, err := Backup(t.Context(), s, f.vault, f.opt, f.job)
	if err == nil || !strings.Contains(err.Error(), "Cache preserved") || len(s.objects) != 0 {
		t.Fatal(err, s.objects)
	}
	s.objects = before
	reads := s.indexGets
	_, st := f.backup(t)
	if s.indexGets != reads || st.ReusedBytes != 4 {
		t.Fatal(st, s.indexGets, reads)
	}
}

func TestRetireRollbackOnMarkerFailure(t *testing.T) {
	f := setup(t)
	s := &indexBenchStore{objects: map[string][]byte{}}
	f.store = s
	write(t, filepath.Join(f.source, "note"), []byte("live"))
	f.backup(t)
	seedRetired(t, f, 4)
	name := filepath.Join(f.opt.CacheDir, "repo-"+f.vault.ID("cache-dir", []byte(f.vault.Fingerprint())), "index.db")
	db, err := sql.Open("sqlite", cacheURI(name, "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TRIGGER stop_delete BEFORE DELETE ON packs BEGIN SELECT RAISE(ABORT,'simulated failure'); END"); err != nil {
		t.Fatal(err)
	}
	f.opt.CacheCleanupProgress = func(done, total int) {
		if done != 0 {
			t.Fatal("reported uncommitted removal", done)
		}
	}
	if _, _, err = Backup(t.Context(), s, f.vault, f.opt, f.job); err == nil || !strings.Contains(err.Error(), "simulated failure") {
		t.Fatal(err)
	}
	for _, table := range []string{"packed", "pack_keys", "chunks", "packs"} {
		want := 4
		if table == "chunks" || table == "packs" {
			want++
		}
		var n int
		if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
			t.Fatal(table, n, err)
		}
	}
	if _, err = db.Exec("DROP TRIGGER stop_delete"); err != nil {
		t.Fatal(err)
	}
	f.opt.CacheCleanupProgress = nil
	_, st := f.backup(t)
	if st.ReusedBytes != 4 || st.UploadedBytes != 0 {
		t.Fatal(st)
	}
}
