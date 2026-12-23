package engine

import (
	"fmt"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestMembershipRestartAndDowngrade(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	open := func() *cache {
		t.Helper()
		c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
		if err != nil {
			t.Fatal(err)
		}
		c.residentLimit = 4096
		return c
	}
	c := open()
	index, ids := testIndex(t, f, 5000)
	contents := make(map[string][]byte)
	for i, id := range ids {
		contents[id] = []byte(fmt.Sprintf("test-%d", i))
	}
	pack, err := WritePack(ctx, f.store, f.vault, contents)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.register(ctx, pack, index); err != nil {
		t.Fatal(err)
	}
	if err = c.saveMembership(ctx); err != nil {
		t.Fatal(err)
	}
	if err = c.tx.Commit(); err != nil {
		t.Fatal(err)
	}
	c.close()
	found, err := CachedChunkPacks(ctx, f.opt.CacheDir, f.vault, ids)
	if err != nil || len(found) != len(ids) {
		t.Fatal(len(found), err)
	}
	c = open()
	defer c.close()
	if !c.packed || c.textIndex || c.small != nil {
		t.Fatal("expected compact-only cache")
	}
	// Commit a small pack to an unopened partition before warmup.
	c.member.probes = 1
	early := f.vault.ID("chunk", []byte("early"))
	if err = c.register(ctx, f.vault.ID("pack", []byte("early")), map[string]int64{early: 1}); err != nil {
		t.Fatal(err)
	}
	c.member.probes = 2048
	if c.absent(ctx, early) {
		t.Fatal("lazy shard lost the new pack")
	}
	for _, id := range ids {
		if c.absent(ctx, id) {
			t.Fatal("false negative after restart")
		}
	}
	if len(c.member.parts[0].words) == 0 {
		t.Fatal("no persistence")
	}
	for i := range 256 {
		if !c.member.tried[i] {
			continue
		}
		for j := range c.member.parts[i].words {
			c.member.parts[i].words[j] = ^uint64(0)
		}
	}
	missing := f.vault.ID("chunk", []byte("missing"))
	if hit, e := c.has(ctx, missing); hit || e != nil {
		t.Fatal("false positive bypassed SQL", e)
	}
	if _, err = c.tx.Exec("UPDATE membership SET generation=?,data=zeroblob(96)", c.generation()); err != nil {
		t.Fatal(err)
	}
	c.member = membership{vault: f.vault, probes: 2048}
	if c.absent(ctx, missing) {
		t.Fatal("trusted damaged shard")
	}
	fresh := f.vault.ID("chunk", []byte("fresh"))
	key, _ := compactID(fresh)
	c.seedPrefix(ctx, int(key[0]))
	if len(c.member.parts[key[0]].words) == 0 {
		t.Fatal("missing progressive shard")
	}
	if err = c.register(ctx, f.vault.ID("pack", []byte("other")), map[string]int64{fresh: 1}); err != nil {
		t.Fatal(err)
	}
	if c.absent(ctx, fresh) {
		t.Fatal("missed new pack")
	}
	if err = c.saveMembership(ctx); err != nil {
		t.Fatal(err)
	}
	c.member = membership{vault: f.vault, probes: 2048}
	if c.absent(ctx, fresh) || len(c.member.parts[key[0]].words) == 0 {
		t.Fatal("missed persisted extension")
	}
	c.livePacks[pack+"2"] = true
	c.member = membership{vault: f.vault, probes: 2048}
	if c.absent(ctx, fresh) || len(c.member.parts[key[0]].words) != 0 {
		t.Fatal("accepted obsolete generation")
	}
	// Older agents re-import dense packs into their own exact table.
	if _, err = c.tx.Exec("INSERT INTO chunks(id,pack) SELECT lower(hex(id)),? FROM packed", pack); err != nil {
		t.Fatal(err)
	}
	if err = c.forgetDense(ctx, pack); err != nil {
		t.Fatal(err)
	}
	got, e := c.chunkPacks(ctx, append(ids, fresh), map[string]string{})
	if e != nil || got[ids[0]] != pack || got[fresh] == "" {
		t.Fatal("mixed lookup", e)
	}
}

func TestMembershipPendingBound(t *testing.T) {
	f := setup(t)
	c := &cache{member: membership{vault: f.vault, probes: 1}, residentLimit: 4096}
	key := f.vault.ID("chunk", []byte("first"))
	c.extendFilter(map[string]int64{key: 1})
	if c.member.pendingCount != 1 || c.member.closed {
		t.Fatal("did not queue early arrival")
	}
	many := make(map[string]int64)
	for i := range 8192 {
		many[fmt.Sprintf("%064x", i)] = 1
	}
	c.extendFilter(many)
	c.member.probes = 2048
	if !c.member.closed || c.absent(t.Context(), key) {
		t.Fatal("overflow should fall back to exact lookups")
	}
	for i := range c.member.pending {
		if c.member.pending[i] != nil {
			t.Fatal("overflow retained early arrivals")
		}
	}
}
