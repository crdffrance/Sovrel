package engine

import (
	"context"
	"fmt"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestDenseTransactionVisibility(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	c.streamFiles = true
	c.small = nil
	c.member = membership{}
	c.residentLimit = 1 << 18
	for i := range 256 {
		c.livePacks[fmt.Sprintf("%064x", i)] = true
	}
	ids := make(map[string]int64)
	for i := range 513 {
		ids[fmt.Sprintf("%064x", i)] = 32
	}
	key := fmt.Sprintf("%064x", 17)
	pack := fmt.Sprintf("%064x", 1001)
	other := fmt.Sprintf("%064x", 1000)
	check := func(want string) {
		t.Helper()
		if has, err := c.has(ctx, key); err != nil || !has {
			t.Fatal("missing chunk", err)
		}
		if has, err := c.has(ctx, other); err != nil || has {
			t.Fatal("false hit", err)
		}
		loc := make(map[string]string)
		if err := c.lookupPacks(ctx, []any{key, other}, loc); err != nil || loc[key] != want || len(loc) != 1 {
			t.Fatal(loc, err)
		}
	}
	if err = c.registerIndex(ctx, pack, ids); err != nil || !c.sortedPending {
		t.Fatal(err, c.sortedPending)
	}
	check(pack)
	if err = c.checkpoint(ctx); err != nil || c.sortedPending {
		t.Fatal(err, c.sortedPending)
	}
	check(pack)
	c.residentLimit = 1 << 18
	if err = c.registerIndex(ctx, other, ids); err != nil || !c.sortedPending {
		t.Fatal(err, c.sortedPending)
	}
	check(other)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if c.flushDense(cancelled) == nil || !c.sortedPending {
		t.Fatal("cancelled flush accepted")
	}
	if err = c.tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = c.db.QueryRow("SELECT COUNT(*) FROM packed").Scan(&n); err != nil || n != len(ids) {
		t.Fatal(n, err)
	}
	if err = c.db.QueryRow("SELECT COUNT(*) FROM pack_keys WHERE pack=?", other).Scan(&n); err != nil || n != 0 {
		t.Fatal("uncommitted pack key", n, err)
	}
}
