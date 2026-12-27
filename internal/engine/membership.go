package engine

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"strings"

	"sovrel.local/sovrel/internal/vault"
)

// Persistent membership is a negative-only accelerator. Each shard covers
// one prefix of complete IDs. Bind it to the sorted set of locally indexed,
// live packs. Never infer a hit, location, or file stamp from this table.
const filterShards = 256
const maxShardWords = 8192 // 16 MiB across all shards

type membership struct {
	vault      *vault.Vault
	probes     int
	generation string
	// Small packs often commit before the first 2048 probes. Keep a
	// bounded tail so a later lazy load can catch up without omissions.
	pending      [filterShards][][32]byte
	pendingCount int
	closed       bool
	tried        [filterShards]bool
	parts        [filterShards]chunkFilter
	dirty        [filterShards]bool
}

func (c *cache) generation() string {
	if c.member.vault == nil {
		return ""
	}
	ids := slices.Sorted(maps.Keys(c.livePacks))
	return c.member.vault.ID("indexed-packs-v1", []byte(strings.Join(ids, "/")))
}
func filterDomain(gen string, i int) string { return fmt.Sprintf("negative-cache-v1/%s/%d", gen, i) }

func (c *cache) absent(ctx context.Context, id string) bool {
	if len(c.filter.words) > 0 {
		return c.filter.absent(id)
	}
	m := &c.member
	if m.vault == nil || c.small != nil || c.residentLimit < 4096 {
		return false
	}
	m.probes++
	if m.probes < 2048 {
		return false
	}
	k, ok := compactID(id)
	if !ok {
		return false
	}
	i := int(k[0])
	if !m.tried[i] && !m.closed {
		m.tried[i] = true
		if m.generation == "" {
			m.generation = c.generation()
		}
		var cipher []byte
		if err := c.tx.QueryRowContext(ctx, "SELECT CASE WHEN length(data)<=? THEN data END FROM membership WHERE part=? AND generation=?", 8*maxShardWords+512, i, m.generation).Scan(&cipher); err == nil && len(cipher) != 0 {
			data, err := m.vault.Open(filterDomain(m.generation, i), cipher)
			if err == nil && len(data) > 8 && len(data)%8 == 0 && len(data)/8-1 <= min(maxShardWords, 2*c.residentLimit/filterShards) {
				count := binary.LittleEndian.Uint64(data)
				if count <= uint64(32*(len(data)/8-1)) {
					p := chunkFilter{words: make([]uint64, len(data)/8-1), count: int(count)}
					for j := range p.words {
						p.words[j] = binary.LittleEndian.Uint64(data[8+j*8:])
					}
					for _, key := range m.pending[i] {
						p.add(key)
					}
					m.pending[i] = nil
					m.parts[i] = p
					m.dirty[i] = m.pendingCount > 0
				}
			}
		}
	}
	// Slowly warm large pre-upgrade caches without a full scan. Spend
	// at most one bounded prefix read per 64K probes, and skip small jobs.
	if !c.sortedPending && len(m.parts[i].words) == 0 && m.probes%65536 == 0 && len(c.livePacks) >= 128 && c.residentLimit >= 1<<18 {
		c.seedPrefix(ctx, i)
	}
	return m.parts[i].absent(id)
}

func (c *cache) extendFilter(index map[string]int64) {
	m := &c.member
	if m.vault == nil || m.probes == 0 || c.small != nil || len(c.filter.words) > 0 {
		return
	}
	if m.generation == "" && !m.closed {
		m.generation = c.generation()
	}
	if !m.closed && len(index) > 8192-m.pendingCount {
		// Continue using updated shards. Unknown ones now need exact
		// lookups or a fresh seed from both current index tables.
		m.closed = true
		clear(m.pending[:])
	}
	for i := range m.parts {
		m.dirty[i] = len(m.parts[i].words) != 0
	}
	for id := range index {
		key, ok := compactID(id)
		if !ok {
			continue
		}
		i := key[0]
		if p := &m.parts[i]; len(p.words) > 0 {
			p.add(key)
		} else if !m.tried[i] && !m.closed {
			m.pending[i] = append(m.pending[i], key)
		}
	}
	if !m.closed {
		m.pendingCount += len(index)
	}
}

func (c *cache) saveMembership(ctx context.Context) error {
	m := &c.member
	if m.vault == nil {
		return nil
	}
	whole := c.filter.partitioned && len(c.filter.words) >= filterShards && len(c.filter.words)%filterShards == 0
	if !whole && !slices.Contains(m.dirty[:], true) {
		return nil
	}
	gen := c.generation()
	var save *sql.Stmt
	for i := range filterShards {
		p := m.parts[i]
		if whole {
			n := len(c.filter.words) / filterShards
			p = chunkFilter{words: c.filter.words[i*n : (i+1)*n], count: c.filter.count / filterShards}
		} else if !m.dirty[i] {
			continue
		}
		if len(p.words) == 0 || len(p.words) > maxShardWords || p.count > 32*len(p.words) {
			continue
		}
		data := make([]byte, 8+8*len(p.words))
		binary.LittleEndian.PutUint64(data, uint64(p.count))
		for j, w := range p.words {
			binary.LittleEndian.PutUint64(data[8+j*8:], w)
		}
		sealed, err := m.vault.Seal(filterDomain(gen, i), data)
		if err != nil {
			return err
		}
		if save == nil {
			save, err = c.tx.PrepareContext(ctx, "INSERT OR REPLACE INTO membership(part,generation,data) VALUES(?,?,?)")
			if err != nil {
				return err
			}
			defer save.Close()
		}
		if _, err = save.ExecContext(ctx, i, gen, sealed); err != nil {
			return err
		}
	}
	return nil
}

// Only publish a shard after exhausting both indexed ranges successfully.
func (c *cache) seedPrefix(ctx context.Context, i int) {
	prefix := fmt.Sprintf("%02x", i)
	n := min(maxShardWords, 2*c.residentLimit/filterShards)
	rows, err := c.tx.QueryContext(ctx, `SELECT id FROM chunks WHERE id>=? AND id<?
    UNION ALL SELECT lower(hex(id)) FROM packed WHERE id>=unhex(?) AND id<unhex(?) LIMIT ?`,
		prefix, prefix+"g", prefix, prefix+strings.Repeat("ff", 32), 32*n+1)
	if err != nil {
		return
	}
	defer rows.Close()
	p := chunkFilter{words: make([]uint64, n)}
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil || p.count >= 32*n {
			return
		}
		key, ok := compactID(id)
		if !ok || int(key[0]) != i {
			return
		}
		p.add(key)
	}
	if rows.Err() == nil && ctx.Err() == nil {
		c.member.parts[i] = p
		c.member.dirty[i] = true
	}
}
