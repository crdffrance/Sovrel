// Package engine writes and reads the immutable version-one repository objects.
// A caller serializes mutations with the repository maintenance lock.
package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const (
	maxChunk    = 2 << 20
	targetPack  = 8 << 20
	maxPackRaw  = targetPack + maxChunk
	maxItems    = 8192
	maxManifest = 512 << 20
)

var codecs sync.Once
var fastEncoder, balancedEncoder *zstd.Encoder
var balancedOnce sync.Once
var balancedErr error
var decoder *zstd.Decoder
var codecErr error

func initCodecs() error {
	codecs.Do(func() {
		fastEncoder, codecErr = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(2))
		if codecErr == nil {
			decoder, codecErr = zstd.NewReader(nil, zstd.WithDecoderConcurrency(2), zstd.WithDecoderMaxMemory(maxManifest), zstd.WithDecodeAllCapLimit(true))
		}
	})
	return codecErr
}

// Skip another compression pass for recognized media only if the
// interior also looks compressed. A magic prefix alone is a poor predictor.
func compressedMedia(data []byte) bool {
	if len(data) < 16<<10 {
		return false
	}
	switch string(data[:4]) {
	case "\x28\xb5\x2f\xfd", "PK\x03\x04", "\x89PNG", "\xfd7zX":
	default:
		if !bytes.HasPrefix(data, []byte{0x1f, 0x8b, 8}) && !bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}) {
			return false
		}
	}
	for _, start := range []int{len(data) / 4, len(data) / 2, len(data) - 4096} {
		var counts [256]int
		for _, b := range data[start : start+4096] {
			counts[b]++
		}
		distinct := 0
		for _, count := range counts {
			if count > 192 {
				return false
			}
			if count > 0 {
				distinct++
			}
		}
		if distinct < 240 {
			return false
		}
	}
	return true
}

// frame encodes the clear length and codec before wrapping the object in AEAD.
func frame(data []byte, profile string) ([]byte, int, error) {
	if len(data) > maxManifest {
		return nil, 0, errors.New("frame exceeds size limit")
	}
	if err := initCodecs(); err != nil {
		return nil, 0, err
	}
	const headerSize = 5
	var encoded []byte
	if profile != "off" && len(data) > 32 && !(profile == "auto" && (compressedMedia(data) || highEntropy(data))) {
		encoder := fastEncoder
		if profile == "balanced" {
			balancedOnce.Do(func() {
				balancedEncoder, balancedErr = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(2))
			})
			if balancedErr != nil {
				return nil, 0, balancedErr
			}
			encoder = balancedEncoder
		}
		// Reserve the framing bytes in the compressor's destination. Avoid
		// allocating an input-sized output and copying the compressed result.
		capacity := min(len(data)+32, min(512<<10, max(512, len(data)/4)))
		encoded = encoder.EncodeAll(data, make([]byte, headerSize, headerSize+capacity))
		if len(encoded)-headerSize < len(data) {
			encoded[0] = 1
			binary.BigEndian.PutUint32(encoded[1:headerSize], uint32(len(data)))
			return encoded, len(data) + headerSize - len(encoded), nil
		}
	}
	var header [headerSize]byte
	binary.BigEndian.PutUint32(header[1:], uint32(len(data)))
	if cap(encoded) >= len(data)+headerSize {
		copy(encoded, header[:])
		return append(encoded[:headerSize], data...), 0, nil
	}
	return append(header[:], data...), 0, nil
}

func unframe(b []byte, limit int) ([]byte, error) {
	if len(b) < 5 {
		return nil, errors.New("incomplete authenticated frame")
	}
	size := int64(binary.BigEndian.Uint32(b[1:5]))
	if size > int64(limit) {
		return nil, errors.New("frame exceeds size limit")
	}
	switch b[0] {
	case 0:
		if len(b)-5 != int(size) {
			return nil, errors.New("invalid raw frame size")
		}
		return b[5:], nil
	case 1:
		if err := initCodecs(); err != nil {
			return nil, err
		}
		plain, err := decoder.DecodeAll(b[5:], make([]byte, 0, int(size)))
		if err != nil {
			return nil, err
		}
		if len(plain) != int(size) {
			return nil, errors.New("invalid decompressed size")
		}
		return plain, nil
	default:
		return nil, errors.New("unknown compression codec")
	}
}

func validID(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}

func getObject(ctx context.Context, s store.Store, v *vault.Vault, key string) ([]byte, int, error) {
	b, e := s.Get(ctx, key)
	if e != nil {
		return nil, 0, e
	}
	out, e := v.Open(key, b)
	if e != nil {
		return nil, len(b), fmt.Errorf("open %s: %w", key, e)
	}
	return out, len(b), nil
}

// Round-trip every new object. An immutable object left by an interrupted
// attempt is reusable only after authenticating its actual stored contents.
func putChecked(ctx context.Context, s store.Store, v *vault.Vault, key string, plain []byte) (uploaded, checked int, err error) {
	b, e := v.Seal(key, plain)
	if e != nil {
		return 0, 0, e
	}
	if e = s.PutNew(ctx, key, b); e == nil {
		uploaded = len(b)
	} else if !errors.Is(e, store.ErrExists) {
		return 0, 0, e
	}
	got, n, e := getObject(ctx, s, v, key)
	// Retry only the immutable readback, never the write.
	for retry := 0; retry < 2 && store.Transient(e); retry++ {
		select {
		case <-ctx.Done():
			return uploaded, n, ctx.Err()
		case <-time.After(250 * time.Millisecond << retry):
		}
		got, n, e = getObject(ctx, s, v, key)
	}
	if e != nil {
		return uploaded, n, e
	}
	if !bytes.Equal(plain, got) {
		// An existing authenticated index can use a different compression
		// profile. Require identical decoded bytes. All new writes and all
		// other object types still require an exact framed readback.
		if uploaded == 0 && strings.HasPrefix(key, "indexes/") {
			expected, err := unframe(plain, 2<<20)
			existing, readErr := unframe(got, 2<<20)
			if err == nil && readErr == nil && bytes.Equal(existing, expected) {
				return uploaded, n, nil
			}
		}
		return uploaded, n, fmt.Errorf("stored contents differ for %s", key)
	}
	return uploaded, n, nil
}

func encodePack(v *vault.Vault, chunks map[string][]byte, profile string) (pack []byte, index map[string]int64, saved int64, err error) {
	if len(chunks) == 0 || len(chunks) > maxItems {
		return nil, nil, 0, errors.New("invalid pack chunk count")
	}
	ids := slices.Sorted(maps.Keys(chunks))
	// Reserve bounded space for the raw payload and per-chunk headers.
	rawSize := 4 + 41*len(ids)
	for _, b := range chunks {
		if len(b) > maxChunk {
			return nil, nil, 0, errors.New("invalid pack chunk")
		}
		rawSize += len(b)
		if rawSize > maxPackRaw+4+41*len(ids) {
			return nil, nil, 0, errors.New("invalid pack size")
		}
	}
	var buf bytes.Buffer
	buf.Grow(rawSize)
	buf.WriteString("RPK1")
	index = make(map[string]int64, len(ids))
	total := 0
	for _, id := range ids {
		b := chunks[id]
		total += len(b)
		if !validID(id) || len(b) == 0 || len(b) > maxChunk || total > maxPackRaw || v.ID("chunk", b) != id {
			return nil, nil, 0, errors.New("invalid pack chunk")
		}
		enc, gain, e := frame(b, profile)
		if e != nil {
			return nil, nil, 0, e
		}
		var header [36]byte
		_, _ = hex.Decode(header[:32], []byte(id))
		binary.BigEndian.PutUint32(header[32:], uint32(len(enc)))
		buf.Write(header[:])
		buf.Write(enc)
		saved += int64(gain)
		index[id] = int64(len(b))
	}
	return buf.Bytes(), index, saved, nil
}

func parsePack(v *vault.Vault, data []byte, id string) (map[string][]byte, error) {
	if len(data) < 4 || string(data[:4]) != "RPK1" || v.ID("pack", data) != id {
		return nil, errors.New("pack identity mismatch")
	}
	out := make(map[string][]byte)
	left := data[4:]
	total := 0
	for len(left) > 0 {
		if len(out) >= maxItems || len(left) < 36 {
			return nil, errors.New("invalid pack header")
		}
		cid := hex.EncodeToString(left[:32])
		n := int64(binary.BigEndian.Uint32(left[32:36]))
		left = left[36:]
		if n > int64(len(left)) || n > maxChunk+5 {
			return nil, errors.New("invalid encoded chunk length")
		}
		b, e := unframe(left[:n], min(maxChunk, maxPackRaw-total))
		if e != nil {
			return nil, e
		}
		if len(b) == 0 || v.ID("chunk", b) != cid {
			return nil, errors.New("chunk authentication mismatch")
		}
		if _, dup := out[cid]; dup {
			return nil, errors.New("duplicate pack chunk")
		}
		total += len(b)
		out[cid] = b
		left = left[n:]
	}
	if len(out) == 0 {
		return nil, errors.New("empty pack")
	}
	return out, nil
}

func writePack(ctx context.Context, s store.Store, v *vault.Vault, chunks map[string][]byte, profile string, stats *model.Stats) (string, map[string]int64, error) {
	pack, index, saved, e := encodePack(v, chunks, profile)
	if e != nil {
		return "", nil, e
	}
	id := v.ID("pack", pack)
	up, down, e := putChecked(ctx, s, v, "packs/"+id, pack)
	stats.UploadedBytes += int64(up)
	stats.VerifiedBytes += int64(down)
	if e != nil {
		return "", nil, e
	}
	// Parse the bytes that were compared equal to the remote readback. This
	// checks decompression, chunk lengths, IDs and the pack identifier together.
	if _, e = parsePack(v, pack, id); e != nil {
		return "", nil, e
	}
	b, e := json.Marshal(index)
	if e != nil {
		return "", nil, e
	}
	enc, _, e := frame(b, "auto")
	if e != nil {
		return "", nil, e
	}
	up, down, e = putChecked(ctx, s, v, "indexes/"+id, enc)
	stats.MetadataBytes += int64(up)
	stats.VerifiedBytes += int64(down)
	if e != nil {
		return "", nil, e
	}
	stats.SavedBytes += saved
	return id, index, nil
}

func WritePack(ctx context.Context, s store.Store, v *vault.Vault, chunks map[string][]byte) (string, error) {
	id, _, err := writePack(ctx, s, v, chunks, "auto", &model.Stats{})
	return id, err
}

func ReadPack(ctx context.Context, s store.Store, v *vault.Vault, id string) (map[string][]byte, error) {
	if !validID(id) {
		return nil, errors.New("invalid pack id")
	}
	b, _, e := getObject(ctx, s, v, "packs/"+id)
	if e != nil {
		return nil, e
	}
	return parsePack(v, b, id)
}

func ReadIndex(ctx context.Context, s store.Store, v *vault.Vault, id string) (map[string]int64, error) {
	if !validID(id) {
		return nil, errors.New("invalid index id")
	}
	b, _, e := getObject(ctx, s, v, "indexes/"+id)
	if e != nil {
		return nil, e
	}
	b, e = unframe(b, 2<<20)
	if e != nil {
		return nil, e
	}
	var out map[string]int64
	if e = json.Unmarshal(b, &out); e != nil {
		return nil, e
	}
	if len(out) == 0 || len(out) > maxItems {
		return nil, errors.New("invalid index entry count")
	}
	var total int64
	for cid, n := range out {
		if !validID(cid) || n <= 0 || n > maxChunk {
			return nil, errors.New("invalid index entry")
		}
		total += n
	}
	if total > maxPackRaw {
		return nil, errors.New("invalid index size")
	}
	return out, nil
}

func publish(ctx context.Context, s store.Store, v *vault.Vault, snap *model.Snapshot, stats *model.Stats, profile string) error {
	data, e := json.Marshal(snap)
	if e != nil {
		return e
	}
	if len(data) > maxManifest {
		return fmt.Errorf("manifest exceeds %d bytes", maxManifest)
	}
	id := v.ID("snapshot", data)
	enc, _, e := frame(data, profile)
	if e != nil {
		return e
	}
	up, down, e := putChecked(ctx, s, v, "snapshots/"+id, enc)
	stats.MetadataBytes += int64(up)
	stats.VerifiedBytes += int64(down)
	if e != nil {
		return e
	}
	// The final PUT is the visibility boundary. Every referenced new object
	// and the manifest have already passed readback verification.
	up, down, e = putChecked(ctx, s, v, "commits/"+id, []byte(id))
	stats.MetadataBytes += int64(up)
	stats.VerifiedBytes += int64(down)
	if e != nil {
		return e
	}
	snap.ID = id
	return nil
}

func ReadSnapshot(ctx context.Context, s store.Store, v *vault.Vault, id string) (model.Snapshot, error) {
	return readSnapshot(ctx, s, v, id, true)
}

// ReadSnapshotHeader checks the commit and manifest without expanding pages.
func ReadSnapshotHeader(ctx context.Context, s store.Store, v *vault.Vault, id string) (model.Snapshot, error) {
	snap, err := readSnapshot(ctx, s, v, id, false)
	snap.Entries, snap.Packs, snap.Pages = nil, nil, nil
	return snap, err
}

func readSnapshot(ctx context.Context, s store.Store, v *vault.Vault, id string, expand bool) (model.Snapshot, error) {
	var snap model.Snapshot
	if !validID(id) {
		return snap, errors.New("invalid snapshot id")
	}
	// The commit pointer and immutable manifest are independent remote reads.
	// Validate both before exposing the snapshot to callers.
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type manifestResult struct {
		snapshot model.Snapshot
		err      error
	}
	manifest := make(chan manifestResult, 1)
	go func() {
		loaded, err := readManifest(readCtx, s, v, id, expand)
		manifest <- manifestResult{snapshot: loaded, err: err}
	}()
	marker, _, e := getObject(readCtx, s, v, "commits/"+id)
	if e != nil {
		cancel()
		<-manifest
		return snap, e
	}
	if string(marker) != id {
		cancel()
		<-manifest
		return snap, errors.New("invalid commit pointer")
	}
	loaded := <-manifest
	return loaded.snapshot, loaded.err
}

// ReadManifest verifies an immutable manifest independently of its commit
// pointer. Use ReadSnapshot for normal restore and snapshot enumeration.
func ReadManifest(ctx context.Context, s store.Store, v *vault.Vault, id string) (model.Snapshot, error) {
	return readManifest(ctx, s, v, id, true)
}
func readManifest(ctx context.Context, s store.Store, v *vault.Vault, id string, expand bool) (model.Snapshot, error) {
	var snap model.Snapshot
	if !validID(id) {
		return snap, errors.New("invalid snapshot id")
	}
	b, _, e := getObject(ctx, s, v, "snapshots/"+id)
	if e != nil {
		return snap, e
	}
	data, e := unframe(b, maxManifest)
	if e != nil {
		return snap, e
	}
	if v.ID("snapshot", data) != id {
		return snap, errors.New("manifest identity mismatch")
	}
	if e = json.Unmarshal(data, &snap); e != nil {
		return snap, e
	}
	if !(snap.Version == 1 && len(snap.Pages) == 0 || snap.Version == 2 && len(snap.Pages) > 0 && len(snap.Entries) == 0) || snap.ID != "" || snap.Job == "" || snap.Host == "" || snap.Created.IsZero() ||
		snap.SkippedLockedFiles < int64(len(snap.SkippedLockedPaths)) || snap.SkippedSourceEntries < int64(len(snap.SkippedSourcePaths)) || snap.OmittedEntries() < 0 {
		return snap, errors.New("invalid manifest header")
	}
	if expand {
		if err := loadPages(ctx, s, v, &snap); err != nil {
			return model.Snapshot{}, err
		}
	}
	snap.ID = id
	return snap, nil
}

// ListSnapshots returns ordered manifest headers without retaining the entry lists.
func ListSnapshots(ctx context.Context, s store.Store, v *vault.Vault, workerLimit ...int) ([]model.Snapshot, error) {
	workers := parallel.DefaultWorkers
	if len(workerLimit) > 0 {
		workers = workerLimit[0]
	}
	keys, e := s.List(ctx, "commits/")
	if e != nil {
		return nil, e
	}
	out := make([]model.Snapshot, 0, len(keys))
	e = parallel.Each(ctx, min(workers, 2), len(keys), func(ctx context.Context, i int) (model.Snapshot, error) {
		return ReadSnapshotHeader(ctx, s, v, strings.TrimPrefix(keys[i], "commits/"))
	}, func(_ int, snap model.Snapshot) error {
		out = append(out, snap)
		return nil
	})
	if e != nil {
		return nil, e
	}
	slices.SortFunc(out, func(a, b model.Snapshot) int {
		if c := a.Created.Compare(b.Created); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}
