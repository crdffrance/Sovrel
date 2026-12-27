package engine

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestResidentChunkIndex(t *testing.T) {
	if residentLimit(1<<40) != 1<<20 || residentLimit(16<<20) > 32768 {
		t.Fatal("unbounded cache")
	}
	ctx := t.Context()
	db, e := sql.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	if _, e = tx.Exec("CREATE TABLE chunks(id TEXT PRIMARY KEY); WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<33000) INSERT INTO chunks SELECT printf('%064x',i) FROM seq"); e != nil {
		t.Fatal(e)
	}
	c := &cache{tx: tx, residentLimit: 32768, probes: 32768}
	if e = c.warmIndex(ctx); e != nil || c.small != nil {
		t.Fatal(e)
	}
	c.residentLimit = 50000
	if e = c.warmIndex(ctx); e != nil || len(c.small) != 33000 {
		t.Fatal(e, len(c.small))
	}
	for _, i := range []int{1, 291, 33000, 33001} {
		ok, e := c.has(ctx, fmt.Sprintf("%064x", i))
		if e != nil || ok != (i <= 33000) {
			t.Fatal(i, e)
		}
	}
	if _, ok := compactID(strings.Repeat("F", 64)); ok {
		t.Fatal("case alias")
	}
}
func TestEntropyHoldThreshold(t *testing.T) {
	x := changeIndex{count: 60, highChanged: 9}
	if x.warning() != "" {
		t.Fatal("premature hold")
	}
	x.highChanged++
	if !strings.Contains(x.warning(), "high entropy") {
		t.Fatal("no alert")
	}
}

func TestShrinkNegativeCacheBeforeNextPack(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := cache{filter: chunkFilter{words: make([]uint64, 1<<16), count: 1}}
	if err := c.tuneCache(t.Context(), db, time.Now(), 16<<20); err != nil {
		t.Fatal(err)
	}
	if len(c.filter.words) != 0 || c.filter.count != 0 {
		t.Fatal("over-budget hints retained until next pack")
	}
}

func TestMembershipShrinksWithinSQLiteBudgetBand(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tc := range []struct{ from, to uint64 }{{32 << 20, 0}, {128 << 20, 112 << 20}} {
		c := new(cache)
		now := time.Now()
		if err := c.tuneCache(t.Context(), db, now, tc.from); err != nil {
			t.Fatal(err)
		}
		old := c.cacheBudget
		c.filter = chunkFilter{words: make([]uint64, 2*c.residentLimit), count: 1}
		c.small = map[[32]byte]struct{}{{}: {}}
		if err := c.tuneCache(t.Context(), db, now.Add(11*time.Second), tc.to); err != nil {
			t.Fatal(err)
		}
		if c.cacheBudget != old || c.residentLimit != residentLimit(tc.to) || len(c.filter.words) != 0 || (c.small == nil) != (tc.to == 0) {
			t.Errorf("budget %d -> %d: SQLite %d -> %d, limit %d, filter words %d, exact entries %d", tc.from, tc.to, old, c.cacheBudget, c.residentLimit, len(c.filter.words), len(c.small))
		}
	}
}

func TestStreamedFilePageBudget(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tc := range []struct {
		stream bool
		memory uint64
		want   int
	}{
		{true, 0, 1024}, {true, 512 << 20, 16 << 10}, {true, 4 << 30, 32 << 10}, {true, 8 << 30, 64 << 10}, {false, 4 << 30, 128 << 10},
	} {
		c := cache{streamFiles: tc.stream}
		if err := c.tuneCache(t.Context(), db, time.Now(), tc.memory); err != nil {
			t.Fatal(err)
		}
		var size int
		if err := db.QueryRow("PRAGMA cache_size").Scan(&size); err != nil || size != -tc.want || c.cacheBudget != tc.want {
			t.Fatal(tc, size, err)
		}
	}
}
