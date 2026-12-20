package engine

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"

	"sovrel.local/sovrel/internal/model"
)

func TestCacheScratchDoesNotReplacePersistentIndex(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	open := func() *cache {
		c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.close)
		return c
	}
	check := func(c *cache) {
		t.Helper()
		var mode string
		var scratch int
		if err := c.tx.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
			t.Fatalf("main cache journal %q: %v", mode, err)
		}
		if err := c.tx.QueryRow("PRAGMA temp_store").Scan(&scratch); err != nil || scratch != 2 {
			t.Fatalf("SQLite scratch mode %d: %v", scratch, err)
		}
	}
	// Overwrite more pages than the default 64 KiB statement journal
	// can hold. Rollback must preserve the previously committed hints.
	batch := func(c *cache, b byte) {
		t.Helper()
		c.fileWrites = nil
		for i := range smallBatchSize {
			c.fileWrites = append(c.fileWrites, fmt.Sprintf("%064x", i), bytes.Repeat([]byte{b}, 4096))
		}
		if err := c.flushFiles(ctx); err != nil {
			t.Fatal(err)
		}
	}
	c := open()
	check(c)
	batch(c, 1)
	if err := c.checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	check(c)
	batch(c, 2)
	c.close()
	c = open()
	check(c)
	var count int
	if err := c.tx.QueryRow("SELECT count(*) FROM files WHERE entry=?", bytes.Repeat([]byte{1}, 4096)).Scan(&count); err != nil || count != smallBatchSize {
		t.Fatalf("expected all committed hints after rollback, got %d: %v", count, err)
	}
}

func TestCacheOpenFailureDuringScan(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", cacheURI(filepath.Join(t.TempDir(), "absent", "index.db"), "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = db.PingContext(ctx)
	if err == nil {
		t.Fatal("opened missing index")
	}
	got := cacheError(ctx, fmt.Errorf("scan root: %w", err))
	var cause *sqlite.Error
	if !errors.Is(got, errCacheOpen) || !errors.As(got, &cause) || cause.Code()&255 != 14 || !strings.Contains(got.Error(), "scan root") {
		t.Fatalf("missing cache context or original failure: %v", got)
	}
	if cacheError(ctx, got) != got {
		t.Fatal("duplicate diagnostic")
	}
	ioErr := errors.New("source error")
	if cacheError(ctx, ioErr) != ioErr {
		t.Fatal("misclassified non-cache error")
	}
}
