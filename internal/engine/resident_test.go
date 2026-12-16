package engine

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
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
