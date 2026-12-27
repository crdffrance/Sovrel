package engine

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Isolate SQLite writes from scanning, encoding, and the remote repository.
// Run each variation in its own process. /proc counts all writes by this test,
// including WAL and checkpoint writes. Every row must survive a fresh reader.
func TestCacheGrowth(t *testing.T) {
	profile := os.Getenv("SOVREL_CACHE_GROWTH")
	if profile == "" {
		t.Skip("opt in with SOVREL_CACHE_GROWTH")
	}
	pageSize, group, ordered := 4096, 65536, false
	switch profile {
	case "control":
	case "ordered":
		ordered = true
	case "compact-page":
		pageSize = 1024
	case "dense":
		group = checkpointChunks
	case "combined":
		pageSize, group, ordered = 1024, checkpointChunks, true
	default:
		t.Fatal("unexpected profile")
	}
	const packSize = 8192
	const total = 144 * packSize
	name := filepath.Join(t.TempDir(), "index.db")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func() *sql.DB {
		db, err := sql.Open("sqlite", cacheURI(name, "_txlock=immediate"))
		check(err)
		db.SetMaxOpenConns(1)
		return db
	}
	writes := func() int64 {
		data, err := os.ReadFile("/proc/self/io")
		check(err)
		for line := range strings.SplitSeq(string(data), "\n") {
			if v, ok := strings.CutPrefix(line, "write_bytes: "); ok {
				n, err := strconv.ParseInt(v, 10, 64)
				check(err)
				return n
			}
		}
		t.Fatal("missing process IO")
		return 0
	}
	db := open()
	defer db.Close()
	_, err := db.Exec(fmt.Sprintf(`PRAGMA page_size=%d; PRAGMA journal_mode=WAL; PRAGMA cache_size=-32768; PRAGMA temp_store=MEMORY;
 CREATE TABLE chunks(id TEXT NOT NULL, pack TEXT NOT NULL, PRIMARY KEY(id,pack)) WITHOUT ROWID;
 CREATE INDEX chunk_pack ON chunks(pack);`, pageSize))
	check(err)
	key := func(i int) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(strconv.Itoa(i)))) }
	start, previous := time.Now(), writes()
	var elapsed time.Duration
	for first := 0; first < total; first += group {
		tx, err := db.BeginTx(t.Context(), nil)
		check(err)
		bulk, err := tx.Prepare(chunkInsert(chunkBatch))
		check(err)
		args := make([]any, chunkBatch+1)
		keys := make([]string, packSize)
		for i := first; i < min(total, first+group); i += packSize {
			args[0] = key(-1 - i)
			for j := range keys {
				keys[j] = key(i + j)
			}
			before := time.Now()
			if ordered {
				slices.Sort(keys)
			}
			for batch := range slices.Chunk(keys, chunkBatch) {
				for slot, id := range batch {
					args[slot+1] = id
				}
				_, err = bulk.ExecContext(t.Context(), args...)
				check(err)
			}
			elapsed += time.Since(before)
		}
		before := time.Now()
		check(bulk.Close())
		check(tx.Commit())
		elapsed += time.Since(before)
	}
	check(db.Close())
	written := writes() - previous
	info, err := os.Stat(name)
	check(err)
	t.Logf("profile=%s rows=%d total=%v inserts_and_commit=%v db_bytes=%d written_bytes=%d", profile, total, time.Since(start), elapsed, info.Size(), written)
	reader := open()
	defer reader.Close()
	var n int
	check(reader.QueryRow("SELECT COUNT(*) FROM chunks").Scan(&n))
	if n != total {
		t.Fatal(n)
	}
	for i := 0; i < total; i += packSize {
		var pack string
		check(reader.QueryRow("SELECT pack FROM chunks WHERE id=?", key(i+packSize-1)).Scan(&pack))
		if pack != key(-1-i) {
			t.Fatal(i)
		}
	}
}

// Compare the same cache and transaction limits with or without the
// in-memory sort. All writes must be visible to a new SQLite connection.
func TestDenseCacheGrowth(t *testing.T) {
	profile := os.Getenv("SOVREL_DENSE_GROWTH")
	if profile == "" {
		t.Skip("opt in with SOVREL_DENSE_GROWTH=direct or sorted")
	}
	if profile != "direct" && profile != "sorted" {
		t.Fatal("invalid growth profile")
	}
	ctx := t.Context()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	path := filepath.Join(t.TempDir(), "index.db")
	open := func() *sql.DB {
		db, err := sql.Open("sqlite", cacheURI(path, "_txlock=immediate"))
		check(err)
		db.SetMaxOpenConns(1)
		return db
	}
	written := func() int64 {
		data, e := os.ReadFile("/proc/self/io")
		check(e)
		for line := range strings.SplitSeq(string(data), "\n") {
			if v, ok := strings.CutPrefix(line, "write_bytes: "); ok {
				n, err := strconv.ParseInt(v, 10, 64)
				check(err)
				return n
			}
		}
		t.Fatal("missing writes")
		return 0
	}
	db := open()
	defer db.Close()
	_, err := db.Exec("PRAGMA journal_mode=WAL; PRAGMA temp_store=MEMORY; PRAGMA cache_size=-32768;" + packedSchema)
	check(err)
	const packs = 384
	key := func(i int) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(strconv.Itoa(i)))) }
	c := &cache{db: db, livePacks: map[string]bool{}, streamFiles: profile == "sorted", residentLimit: 1 << 18}
	start, prev := time.Now(), written()
	sorted := false
	for i := range packs {
		if i%32 == 0 {
			c.tx, err = db.BeginTx(ctx, nil)
			check(err)
			c.denseInsert, err = c.tx.PrepareContext(ctx, packedValues(chunkBatch))
			check(err)
			c.sortedInsert = nil
		}
		idx := make(map[string]int64, maxItems)
		for j := range maxItems {
			idx[key(i*maxItems+j)] = 32
		}
		id := key(-1 - i)
		check(c.registerDense(ctx, id, idx))
		sorted = sorted || c.sortedPending
		c.livePacks[id] = true
		if i%32 == 31 {
			check(c.flushDense(ctx))
			check(c.tx.Commit())
		}
	}
	if sorted != c.streamFiles {
		t.Fatal("incorrect path")
	}
	check(db.Close())
	t.Logf("profile=%s rows=%d elapsed=%v written_bytes=%d", profile, packs*maxItems, time.Since(start), written()-prev)
	reader := open()
	defer reader.Close()
	var count int
	check(reader.QueryRow("SELECT COUNT(*) FROM packed").Scan(&count))
	if count != packs*maxItems {
		t.Fatal(count)
	}
	for i := range packs {
		var id string
		check(reader.QueryRow("SELECT pack FROM packed JOIN pack_keys USING(n) WHERE id=unhex(?)", key((i+1)*maxItems-1)).Scan(&id))
		if id != key(-1-i) {
			t.Fatal(i, id)
		}
	}
}
