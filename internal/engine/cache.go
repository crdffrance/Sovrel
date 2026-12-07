package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"sovrel.local/sovrel/internal/model"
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
	if e = c.sync(ctx, s, v, stats, opt.Debug); e != nil {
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

func (c *cache) sync(ctx context.Context, s store.Store, v *vault.Vault, stats *model.Stats, debug func(string)) error {
	packs, e := s.List(ctx, "packs/")
	if e != nil {
		return e
	}
	indexes, e := s.List(ctx, "indexes/")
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
	for id, hasIndex := range remote {
		if hasIndex && cached[id] {
			continue
		}
		var index map[string]int64
		if hasIndex {
			index, e = ReadIndex(ctx, s, v, id)
		} else {
			// A previous process may have uploaded a pack and stopped before the
			// index PUT. Recover the index by reading and validating that actual pack.
			if debug != nil {
				debug("Recovering an index for an interrupted pack")
			}
			var chunks map[string][]byte
			chunks, e = ReadPack(ctx, s, v, id)
			if e == nil {
				index = map[string]int64{}
				for k, b := range chunks {
					index[k] = int64(len(b))
				}
				var data, enc []byte
				data, e = json.Marshal(index)
				if e == nil {
					enc, _, e = frame(data, true)
				}
				if e == nil {
					var up, down int
					up, down, e = putChecked(ctx, s, v, "indexes/"+id, enc)
					stats.MetadataBytes += int64(up)
					stats.VerifiedBytes += int64(down)
				}
			}
		}
		if e != nil {
			return e
		}
		if e = c.register(ctx, id, index); e != nil {
			return e
		}
	}
	return nil
}

type fileStamp struct {
	Device, Inode      uint64
	Size, Mtime, Ctime int64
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
