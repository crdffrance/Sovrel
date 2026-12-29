package sqlbackup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/space"
)

func sqliteURI(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func CheckSQLite(ctx context.Context, path string) error {
	// Immutable only for the isolated, closed destination. Never ignore a live WAL.
	db, e := sql.Open("sqlite", sqliteURI(path)+"?mode=ro&immutable=1&_pragma=trusted_schema(0)")
	if e != nil {
		return e
	}
	defer db.Close()
	var result string
	if e = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); e != nil {
		return e
	}
	if result != "ok" {
		return errors.New("SQLite integrity check failed")
	}
	return nil
}

// SQLiteSnapshot uses short online-backup steps. Holding a read transaction
// over an upload would prevent WAL recycling on the live service.
func SQLiteSnapshot(ctx context.Context, src, cache string, guard func() (os.FileInfo, error), consume func(io.Reader, time.Time) error) (err error) {
	before, err := guard()
	if err != nil {
		return err
	}
	if before.Size() < 100 {
		return errors.New("invalid or uninitialized SQLite database")
	}
	dir, err := privatefile.MakeRestoreTestDir(cache, ".sqlite-copy-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err = privatefile.Restrict(dir, 0700); err != nil {
		return err
	}
	dest := filepath.Join(dir, "snapshot.db")
	captured := time.Now().UTC()
	if err = copySQLite(ctx, src, dest); err != nil {
		return fmt.Errorf("online SQLite copy: %w", err)
	}
	after, err := guard()
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) {
		return errors.New("SQLite database replaced during capture")
	}
	if err = CheckSQLite(ctx, dest); err != nil {
		return err
	}
	f, err := os.Open(dest)
	if err != nil {
		return err
	}
	defer f.Close()
	return consume(f, captured)
}

func copySQLite(ctx context.Context, src, dest string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	db, err := sql.Open("sqlite", sqliteURI(src)+"?mode=ro&_pragma=trusted_schema(0)&_pragma=busy_timeout(500)")
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var pages, size int64
	if err = conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&size); err != nil {
		return err
	}
	if err = conn.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		return err
	}
	const reserve = 64 << 20
	if size < 512 || size > 65536 || pages < 1 || pages > 1<<32 {
		return errors.New("invalid SQLite page dimensions")
	}
	dir := filepath.Dir(dest)
	if err = space.Check(dir, uint64(size*pages)+reserve); err != nil {
		return err
	}
	return conn.Raw(func(raw any) (err error) {
		c, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite online backup unavailable")
		}
		b, err := c.NewBackup(sqliteURI(dest))
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, b.Finish()) }()
		stalls := 0
		for i := 0; ; i++ {
			if err = ctx.Err(); err != nil {
				return err
			}
			if i%16 == 0 {
				if err = space.Check(dir, reserve); err != nil {
					return err
				}
			}
			more, e := b.Step(int32((1 << 20) / size))
			if e != nil {
				var code *sqlite.Error
				if !errors.As(e, &code) || (code.Code()&255 != 5 && code.Code()&255 != 6) || stalls >= 8 {
					return e
				}
				stalls++
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(stalls) * 25 * time.Millisecond):
				}
				continue
			}
			stalls = 0
			if !more {
				return nil
			}
		}
	})
}
