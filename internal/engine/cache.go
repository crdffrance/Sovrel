package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	_ "modernc.org/sqlite"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// All cache writes for a backup are batched in one transaction. Losing them
// after a crash only costs a rescan of the repository's authenticated indexes.
type cache struct {
	db                       *sql.DB
	tx                       *sql.Tx
	known, lookup, save, add *sql.Stmt
}

// CachedChunkPacks returns untrusted pack hints from the backup cache. A
// restore must authenticate the corresponding remote indexes and packs before
// using them. Missing or damaged local cache data should trigger a remote scan.
func CachedChunkPacks(ctx context.Context, cacheDir string, v *vault.Vault, chunks []string) (map[string]string, error) {
	result := make(map[string]string, len(chunks))
	if len(chunks) == 0 {
		return result, nil
	}
	file := filepath.Join(cacheDir, "repo-"+v.ID("cache-dir", []byte(v.Fingerprint())), "index.db")
	info, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("cache index is not a regular file")
	}
	dsn := (&url.URL{Scheme: "file", Path: file, RawQuery: "mode=ro"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	stmt, err := db.PrepareContext(ctx, "SELECT pack FROM chunks WHERE id=? LIMIT 1")
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	for _, chunk := range chunks {
		if _, ok := result[chunk]; ok {
			continue
		}
		var pack string
		if err := stmt.QueryRowContext(ctx, chunk).Scan(&pack); err != nil {
			return nil, err
		}
		if !validID(pack) {
			return nil, fmt.Errorf("invalid cached pack ID")
		}
		result[chunk] = pack
	}
	return result, nil
}

func openCache(ctx context.Context, s store.Store, v *vault.Vault, opt model.Options, stats *model.Stats) (*cache, error) {
	dir := filepath.Join(opt.CacheDir, "repo-"+v.ID("cache-dir", []byte(v.Fingerprint())))
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	path := filepath.Join(dir, "index.db")
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = f.Close(); e != nil {
		return nil, e
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	c := &cache{db: db}
	if _, e = db.ExecContext(ctx, `
 PRAGMA journal_mode=WAL;
 CREATE TABLE IF NOT EXISTS packs(id TEXT PRIMARY KEY) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS chunks(id TEXT NOT NULL, pack TEXT NOT NULL, PRIMARY KEY(id,pack)) WITHOUT ROWID;
 CREATE INDEX IF NOT EXISTS chunk_pack ON chunks(pack);
 CREATE TABLE IF NOT EXISTS files(id TEXT PRIMARY KEY, entry BLOB NOT NULL) WITHOUT ROWID;`); e != nil {
		db.Close()
		return nil, e
	}
	c.tx, e = db.BeginTx(ctx, nil)
	if e != nil {
		db.Close()
		return nil, e
	}
	for _, p := range []struct {
		ptr **sql.Stmt
		q   string
	}{
		{&c.known, "SELECT 1 FROM chunks WHERE id=? LIMIT 1"},
		{&c.lookup, "SELECT entry FROM files WHERE id=?"},
		{&c.save, "INSERT OR REPLACE INTO files(id,entry) VALUES(?,?)"},
		{&c.add, "INSERT OR IGNORE INTO chunks(id,pack) VALUES(?,?)"},
	} {
		*p.ptr, e = c.tx.PrepareContext(ctx, p.q)
		if e != nil {
			c.close()
			return nil, e
		}
	}
	if e = c.sync(ctx, s, v, stats, opt.Workers, opt.Debug); e != nil {
		c.close()
		return nil, e
	}
	return c, nil
}

func (c *cache) close() {
	if c.tx != nil {
		_ = c.tx.Rollback()
	}
	_ = c.db.Close()
}
func (c *cache) has(ctx context.Context, id string) (bool, error) {
	var one int
	e := c.known.QueryRowContext(ctx, id).Scan(&one)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	return e == nil, e
}
func (c *cache) register(ctx context.Context, id string, index map[string]int64) error {
	for chunk := range index {
		if _, e := c.add.ExecContext(ctx, chunk, id); e != nil {
			return e
		}
	}
	_, e := c.tx.ExecContext(ctx, "INSERT OR IGNORE INTO packs(id) VALUES(?)", id)
	return e
}

func (c *cache) sync(ctx context.Context, s store.Store, v *vault.Vault, stats *model.Stats, workers int, debug func(string)) error {
	var packs, indexes []string
	prefixes := []string{"packs/", "indexes/"}
	e := parallel.Each(ctx, workers, len(prefixes), func(ctx context.Context, i int) ([]string, error) {
		return s.List(ctx, prefixes[i])
	}, func(i int, keys []string) error {
		if i == 0 {
			packs = keys
		} else {
			indexes = keys
		}
		return nil
	})
	if e != nil {
		return e
	}
	if debug != nil {
		debug(fmt.Sprintf("Remote cache index: %d packs, %d indexes", len(packs), len(indexes)))
	}
	remote := map[string]bool{}
	for _, p := range packs {
		id := strings.TrimPrefix(p, "packs/")
		if !validID(id) {
			return fmt.Errorf("invalid pack key %q", p)
		}
		remote[id] = false
	}
	for _, key := range indexes {
		id := strings.TrimPrefix(key, "indexes/")
		if _, ok := remote[id]; !ok {
			return fmt.Errorf("pack missing for %s", key)
		}
		remote[id] = true
	}
	rows, e := c.tx.QueryContext(ctx, "SELECT id FROM packs")
	if e != nil {
		return e
	}
	cached := map[string]bool{}
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return e
		}
		cached[id] = true
	}
	if e = rows.Err(); e != nil {
		rows.Close()
		return e
	}
	if e = rows.Close(); e != nil {
		return e
	}
	for id := range cached {
		if _, ok := remote[id]; !ok {
			if _, e = c.tx.ExecContext(ctx, "DELETE FROM chunks WHERE pack=?", id); e != nil {
				return e
			}
			if _, e = c.tx.ExecContext(ctx, "DELETE FROM packs WHERE id=?", id); e != nil {
				return e
			}
		}
	}
	type indexResult struct {
		index     map[string]int64
		metadata  int64
		verified  int64
		recovered bool
	}
	ids := make([]string, 0, len(remote))
	for id := range remote {
		if !remote[id] || !cached[id] {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return parallel.Each(ctx, workers, len(ids), func(ctx context.Context, i int) (indexResult, error) {
		id := ids[i]
		if replica, ok := s.(interface {
			Ensure(context.Context, string) error
		}); ok {
			if err := replica.Ensure(ctx, "packs/"+id); err != nil {
				return indexResult{}, err
			}
			if remote[id] {
				if err := replica.Ensure(ctx, "indexes/"+id); err != nil {
					return indexResult{}, err
				}
			}
		}
		var result indexResult
		if remote[id] {
			var err error
			result.index, err = ReadIndex(ctx, s, v, id)
			return result, err
		}
		result.recovered = true
		// A previous process may have uploaded a pack and stopped before the
		// index PUT. Recover the index by reading and validating that actual pack.
		chunks, err := ReadPack(ctx, s, v, id)
		if err != nil {
			return result, err
		}
		result.index = make(map[string]int64, len(chunks))
		for k, b := range chunks {
			result.index[k] = int64(len(b))
		}
		data, err := json.Marshal(result.index)
		if err != nil {
			return result, err
		}
		enc, _, err := frame(data, "auto")
		if err != nil {
			return result, err
		}
		up, down, err := putChecked(ctx, s, v, "indexes/"+id, enc)
		result.metadata, result.verified = int64(up), int64(down)
		return result, err
	}, func(i int, result indexResult) error {
		stats.MetadataBytes += result.metadata
		stats.VerifiedBytes += result.verified
		if result.recovered && debug != nil {
			debug("Recovered an index for an interrupted pack")
		}
		return c.register(ctx, ids[i], result.index)
	})
}

type fileStamp struct {
	Device, Inode      uint64
	Size, Mtime, Ctime int64
	Birthtime          int64 `json:",omitempty"`
}
type cachedFile struct {
	Stat   fileStamp
	Chunks []string
}

func (c *cache) getFile(ctx context.Context, v *vault.Vault, id string, st fileStamp) ([]string, bool, error) {
	var cipher []byte
	e := c.lookup.QueryRowContext(ctx, id).Scan(&cipher)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, false, nil
	}
	if e != nil {
		return nil, false, e
	}
	data, e := v.Open("cache/"+id, cipher)
	if e != nil {
		return nil, false, fmt.Errorf("unauthenticated local cache record: %w", e)
	}
	var f cachedFile
	if e = json.Unmarshal(data, &f); e != nil {
		return nil, false, e
	}
	if f.Stat != st {
		return nil, false, nil
	}
	for _, k := range f.Chunks {
		ok, e := c.has(ctx, k)
		if e != nil || !ok {
			return nil, false, e
		}
	}
	return f.Chunks, true, nil
}

func (c *cache) saveFile(ctx context.Context, v *vault.Vault, id string, st fileStamp, chunks []string) error {
	data, e := json.Marshal(cachedFile{st, chunks})
	if e != nil {
		return e
	}
	cipher, e := v.Seal("cache/"+id, data)
	if e != nil {
		return e
	}
	_, e = c.save.ExecContext(ctx, id, cipher)
	return e
}
