package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestCompactHintPages(t *testing.T) {
	raw := make([]byte, smallBatchSize*hintRecordBytes)
	for i := range smallBatchSize {
		p := raw[i*hintRecordBytes:]
		path := sha256.Sum256([]byte(fmt.Sprint("path", i)))
		chunk := sha256.Sum256([]byte(fmt.Sprint("chunk", i)))
		pack := sha256.Sum256([]byte(fmt.Sprint("pack", i/64)))
		copy(p, path[:])
		put := binary.LittleEndian.PutUint64
		put(p[32:], 1)
		put(p[40:], uint64(100+i))
		put(p[48:], 32)
		put(p[56:], uint64(int64(i-63)*30000))
		put(p[64:], uint64(int64(i-63)*30000))
		p[80] = 5
		copy(p[81:], chunk[:])
		copy(p[113:], pack[:])
	}
	for i := 1; i <= smallBatchSize; i++ {
		data := raw[:i*hintRecordBytes]
		encoded := compressHints(data)
		decoded, err := expandHints(encoded)
		if err != nil || !bytes.Equal(decoded, data) {
			t.Fatalf("rows %d: %v", i, err)
		}
	}
	encoded := compressHints(raw)
	if len(encoded)*100 > len(raw)*60 {
		t.Fatal(len(encoded))
	}
	t.Logf("page before=%d after=%d", len(raw), len(encoded))
	for _, bad := range [][]byte{nil, {0}, {0, 1}, {2, 1}, encoded[:34], encoded[:len(encoded)-1], append(bytes.Clone(encoded), encoded[1:]...)} {
		if _, err := expandHints(bad); err == nil {
			t.Fatal("invalid framing accepted")
		}
	}
	rnd := rand.New(rand.NewPCG(1234, 98))
	for i := range raw {
		raw[i] = byte(rnd.Uint32())
	}
	for i := range smallBatchSize {
		raw[i*hintRecordBytes+80] = 7
	}
	encoded = compressHints(raw)
	decoded, err := expandHints(encoded)
	if err != nil || !bytes.Equal(decoded, raw) || encoded[0] != 0 {
		t.Fatal("uncompressible page fallback", err)
	}
}

func TestCompactHintBackup(t *testing.T) {
	if testing.Short() {
		t.Skip("dense filesystem test")
	}
	f := setup(t)
	f.opt.Workers, f.opt.StreamManifest = 4, true
	const count = entriesPerPage + smallBatchSize*4
	name := func(i int) string {
		return filepath.Join(f.source, fmt.Sprintf("part-%04d", i/1024), fmt.Sprintf("%05d", i))
	}
	for i := range count {
		write(t, name(i), []byte(fmt.Sprint("fixture", i)))
	}
	check := func(expected int64) {
		t.Helper()
		_, stats := f.backup(t)
		if stats.Files != count || stats.SourceReadFiles != expected {
			t.Fatalf("files %d, read %d want %d", stats.Files, stats.SourceReadFiles, expected)
		}
	}
	check(count)
	c, e := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if c != nil {
			c.close()
		}
	}()
	if !c.compactHints {
		t.Skip("streamed cache unavailable on this filesystem")
	}
	var key string
	if e = c.tx.QueryRow("SELECT id FROM files WHERE id LIKE 'g3:%' LIMIT 1").Scan(&key); e != nil {
		t.Fatal(e)
	}
	if _, e = c.tx.Exec("UPDATE files SET entry=zeroblob(128) WHERE id=?", key); e != nil {
		t.Fatal(e)
	}
	if _, e = c.loadHints(t.Context(), f.vault, key); e == nil {
		t.Fatal("corrupt compact page accepted")
	}
	c.close()
	c = nil
	check(0)
	write(t, name(count-3), []byte("replaced after first run"))
	check(1)
	check(0)
}
func TestColdStreamMembership(t *testing.T) {
	c := cache{streamFiles: true, cold: true, residentLimit: 1 << 20, small: make(map[[32]byte]struct{}, 1<<18)}
	for i := range 1 << 18 {
		var k [32]byte
		binary.LittleEndian.PutUint32(k[:], uint32(i))
		c.small[k] = struct{}{}
	}
	key := strings.Repeat("e", 64)
	c.updateMembership(map[string]int64{key: 1})
	if c.filter.absent(key) || len(c.filter.words) != maxShardWords*filterShards {
		t.Fatal("wrong cold filter size or missing key")
	}
	c.residentLimit = 1 << 16
	c.updateMembership(map[string]int64{key: 1})
	if len(c.filter.words) != 0 || c.filter.absent(key) {
		t.Fatal("pressure should drop filter without a false negative")
	}
}

func TestShrinkKeepsEveryPartition(t *testing.T) {
	f := chunkFilter{words: make([]uint64, 2<<20), partitioned: true}
	key := func(i int) [32]byte { return sha256.Sum256([]byte(fmt.Sprint(i))) }
	for i := range 50000 {
		f.add(key(i))
	}
	for _, limit := range []int{1200000, 1 << 19} {
		f.shrink(limit)
		if len(f.words) == 0 || len(f.words) > limit {
			t.Fatal(len(f.words))
		}
		for i := range 50000 {
			if f.absent(fmt.Sprintf("%x", key(i))) {
				t.Fatalf("lost key %d", i)
			}
		}
	}
}
