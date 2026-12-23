// Standalone synthetic index experiment. No production repository access.
package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/cockroachdb/pebble"
	_ "modernc.org/sqlite"
)

const width = 8192

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func key(i int) []byte {
	b := sha256.Sum256(binary.BigEndian.AppendUint64(nil, uint64(i)))
	return b[:]
}
func pack(i int) string { return fmt.Sprintf("%064x", i+1) }
func main() {
	mode := flag.String("index", "compact", "compact, text or pebble")
	count := flag.Int("packs", 32, "8192 unique chunks per pack")
	flag.Parse()
	if *count < 2 || *count > 1024 {
		panic("packs must be in 2..1024")
	}
	dir, err := os.MkdirTemp("", "index-bench-*")
	must(err)
	defer os.RemoveAll(dir)
	var db *sql.DB
	var kv *pebble.DB
	var find *sql.Stmt
	open := func() {
		if *mode == "pebble" {
			kv, err = pebble.Open(dir, &pebble.Options{})
			must(err)
			return
		}
		db, err = sql.Open("sqlite", filepath.Join(dir, "index.db"))
		must(err)
		db.SetMaxOpenConns(1)
		ddl := "CREATE TABLE IF NOT EXISTS chunks(id TEXT,pack TEXT,PRIMARY KEY(id,pack)) WITHOUT ROWID;"
		query := "SELECT pack FROM chunks WHERE id=? LIMIT 1"
		if *mode == "compact" {
			ddl = "CREATE TABLE IF NOT EXISTS packs(n INTEGER PRIMARY KEY,name TEXT UNIQUE);CREATE TABLE IF NOT EXISTS chunks(id BLOB,pack INTEGER,PRIMARY KEY(id,pack)) WITHOUT ROWID;"
			query = "SELECT name FROM chunks JOIN packs ON n=pack WHERE id=? LIMIT 1"
		} else if *mode != "text" {
			panic("unknown index")
		}
		_, err = db.Exec("PRAGMA journal_mode=WAL;PRAGMA synchronous=FULL;" + ddl + "CREATE INDEX IF NOT EXISTS bypack ON chunks(pack)")
		must(err)
		find, err = db.Prepare(query)
		must(err)
	}
	closeDB := func() {
		if kv != nil {
			must(kv.Close())
			return
		}
		must(find.Close())
		must(db.Close())
	}
	id := func(k []byte) any {
		if *mode == "text" {
			return hex.EncodeToString(k)
		}
		return k
	}
	write := func(i int, remove bool) {
		keys := make([][]byte, width)
		for j := range keys {
			keys[j] = key(i*width + j)
		}
		slices.SortFunc(keys, bytes.Compare)
		name := pack(i)
		if kv != nil {
			batch := kv.NewBatch()
			defer batch.Close()
			for _, k := range keys {
				// Store both directions, including duplicate locations.
				f := binary.BigEndian.AppendUint32(append([]byte{1}, k...), uint32(i))
				rev := append(binary.BigEndian.AppendUint32([]byte{2}, uint32(i)), k...)
				if remove {
					must(batch.Delete(f, nil))
					must(batch.Delete(rev, nil))
				} else {
					must(batch.Set(f, nil, nil))
					must(batch.Set(rev, nil, nil))
				}
			}
			pk := binary.BigEndian.AppendUint32([]byte{3}, uint32(i))
			if remove {
				must(batch.Delete(pk, nil))
			} else {
				must(batch.Set(pk, []byte(name), nil))
			}
			must(batch.Commit(pebble.Sync))
			return
		}
		tx, e := db.Begin()
		must(e)
		var p any = name
		if *mode == "compact" {
			p = i
			if !remove {
				_, e = tx.Exec("INSERT INTO packs VALUES(?,?)", i, name)
				must(e)
			}
		}
		if remove {
			_, e = tx.Exec("DELETE FROM chunks WHERE pack=?", p)
			must(e)
			if *mode == "compact" {
				_, e = tx.Exec("DELETE FROM packs WHERE n=?", i)
				must(e)
			}
		} else {
			var q bytes.Buffer
			q.WriteString("INSERT INTO chunks VALUES ")
			for j := range 256 {
				if j > 0 {
					q.WriteByte(',')
				}
				q.WriteString("(?,?)")
			}
			stmt, e := tx.Prepare(q.String())
			must(e)
			for batch := range slices.Chunk(keys, 256) {
				var args [512]any
				for j, k := range batch {
					args[2*j], args[2*j+1] = id(k), p
				}
				_, e = stmt.Exec(args[:]...)
				must(e)
			}
			must(stmt.Close())
		}
		must(tx.Commit())
	}
	lookup := func(i int) string {
		k := key(i)
		if kv != nil {
			prefix := append([]byte{1}, k...)
			it, e := kv.NewIter(nil)
			must(e)
			defer it.Close()
			if !it.SeekGE(prefix) || !bytes.HasPrefix(it.Key(), prefix) {
				must(it.Error())
				return ""
			}
			data, cl, e := kv.Get(append([]byte{3}, it.Key()[33:]...))
			must(e)
			defer cl.Close()
			return string(data)
		}
		var name string
		err := find.QueryRow(id(k)).Scan(&name)
		if err != sql.ErrNoRows {
			must(err)
		}
		return name
	}
	r := map[string]any{"index": *mode, "chunks": width * *count}
	open()
	start := time.Now()
	for i := range *count {
		write(i, false)
	}
	r["insert_ms"] = time.Since(start).Milliseconds()
	start = time.Now()
	if kv != nil {
		must(kv.Flush())
		must(kv.Compact([]byte{1}, []byte{4}, true))
	}
	closeDB()
	r["settle_ms"] = time.Since(start).Milliseconds()
	var size int64
	must(filepath.Walk(dir, func(_ string, fi os.FileInfo, e error) error {
		if e == nil && fi.Mode().IsRegular() {
			size += fi.Size()
		}
		return e
	}))
	r["bytes"] = size
	open()
	start = time.Now()
	for j := range 20000 {
		i := j * 7919 % (width * *count)
		if lookup(i) != pack(i/width) || lookup(i+width**count) != "" {
			panic("lookup")
		}
	}
	r["lookup_ms"] = time.Since(start).Milliseconds()
	start = time.Now()
	write(0, true)
	r["prune_ms"] = time.Since(start).Milliseconds()
	closeDB()
	open()
	for i := range width {
		if lookup(i) != "" || lookup(i+width) != pack(1) {
			panic("prune")
		}
	}
	closeDB()
	must(json.NewEncoder(os.Stdout).Encode(r))
}
