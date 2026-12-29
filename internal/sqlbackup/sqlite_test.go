package sqlbackup

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteWALSnapshot(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "active #1.db")
	db, e := sql.Open("sqlite", sqliteURI(src))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if _, e = db.Exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE items(n integer); INSERT INTO items VALUES(7)"); e != nil {
		t.Fatal(e)
	}
	tx, e := db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	if _, e = tx.Exec("INSERT INTO items VALUES(9)"); e != nil {
		t.Fatal(e)
	}
	dst := filepath.Join(dir, "copy.sqlite")
	cache := t.TempDir()
	guard := func() (os.FileInfo, error) { return os.Stat(src) }
	capture := func(ctx context.Context) error {
		return SQLiteSnapshot(ctx, src, cache, guard, func(r io.Reader, _ time.Time) error {
			f, e := os.Create(dst)
			if e != nil {
				return e
			}
			_, e = io.Copy(f, r)
			return errors.Join(e, f.Close())
		})
	}
	if e = capture(t.Context()); e != nil {
		t.Fatal(e)
	}
	restored, e := sql.Open("sqlite", sqliteURI(dst)+"?mode=ro&immutable=1")
	if e != nil {
		t.Fatal(e)
	}
	defer restored.Close()
	var sum int
	if e = restored.QueryRow("SELECT sum(n) FROM items").Scan(&sum); e != nil || sum != 7 {
		t.Fatal(e, sum)
	}
	cancelled, stop := context.WithCancel(t.Context())
	stop()
	if e = capture(cancelled); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if ls, e := os.ReadDir(cache); e != nil || len(ls) != 0 {
		t.Fatal(e, ls)
	}
}
