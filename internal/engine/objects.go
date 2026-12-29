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
	"strconv"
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

// Short matches dominate repeated file records. Keep the existing zstd
// wire codec, independent of payload compression or the user's profiles.
const pageCompression = "manifest-auto"

const widePageCompression = "manifest-auto-wide"
const indexCompression = "index-auto"

// A short history fits the highly repetitive sorted hex records. The
// on-disk codec remains zstd, independent of the payload compression mode.
var indexEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(2), zstd.WithWindowSize(8<<10))
})

var widePageEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(2), zstd.WithWindowSize(64<<10))
})
var pageEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(2), zstd.WithWindowSize(32<<10))
})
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
	case "7z\xbc\xaf", "Rar!", "BZh1", "BZh2", "BZh3", "BZh4", "BZh5", "BZh6", "BZh7", "BZh8", "BZh9", "\x04\x22\x4d\x18", "PK\x07\x08",
		"\x28\xb5\x2f\xfd", "PK\x03\x04", "\x89PNG", "\xfd7zX":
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
	return frameInto(nil, data, profile)
}

// frameInto may use the caller's free space for either representation.
// The packer supplies only the tail beyond all previously encoded frames.
func frameInto(dst, data []byte, profile string) ([]byte, int, error) {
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
		if profile == pageCompression || profile == widePageCompression || profile == indexCompression {
			var err error
			get := pageEncoder
			if profile == widePageCompression {
				get = widePageEncoder
			} else if profile == indexCompression {
				get = indexEncoder
			}
			encoder, err = get()
			if err != nil {
				return nil, 0, err
			}
		}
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
		if profile == indexCompression {
			capacity = len(data)/2 + 1024
		}
		if cap(dst) < headerSize+capacity {
			dst = make([]byte, headerSize, headerSize+capacity)
		}
		encoded = encoder.EncodeAll(data, dst[:headerSize])
		if len(encoded)-headerSize < len(data) {
			encoded[0] = 1
			binary.BigEndian.PutUint32(encoded[1:headerSize], uint32(len(data)))
			return encoded, len(data) + headerSize - len(encoded), nil
		}
	}
	var header [headerSize]byte
	binary.BigEndian.PutUint32(header[1:], uint32(len(data)))
	if cap(dst) >= len(data)+headerSize {
		copy(dst[:headerSize], header[:])
		return append(dst[:headerSize], data...), 0, nil
	}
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

var lowerHex = func() [256]bool {
	var valid [256]bool
	for _, c := range "0123456789abcdef" {
		valid[c] = true
	}
	return valid
}()

func validID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !lowerHex[s[i]] {
			return false
		}
	}
	return true
}

func recordSpan(s store.Store, phase string) func() {
	u, ok := s.(*uploadTiming)
	if !ok || u.stages == nil {
		return func() {}
	}
	start := time.Now()
	return func() {
		u.mu.Lock()
		u.stages[phase] += time.Since(start)
		u.mu.Unlock()
	}
}

func getObject(ctx context.Context, s store.Store, v *vault.Vault, key string) ([]byte, int, error) {
	stop := recordSpan(s, "repository_read")
	b, e := s.Get(ctx, key)
	stop()
	if e != nil {
		return nil, 0, e
	}
	stop = recordSpan(s, "open")
	out, e := v.Open(key, b)
	stop()
	if e != nil {
		return nil, len(b), fmt.Errorf("open %s: %w", key, e)
	}
	return out, len(b), nil
}

func checkedRead(ctx context.Context, s store.Store, v *vault.Vault, key string) ([]byte, int, error) {
	got, n, err := getObject(ctx, s, v, key)
	// Retry only the immutable readback, never the write.
	for retry := 0; retry < 2 && store.Transient(err); retry++ {
		select {
		case <-ctx.Done():
			return nil, n, ctx.Err()
		case <-time.After(250 * time.Millisecond << retry):
		}
		got, n, err = getObject(ctx, s, v, key)
	}
	return got, n, err
}

// Round-trip every new object. An immutable object left by an interrupted
// attempt is reusable only after authenticating its actual stored contents.
func putChecked(ctx context.Context, s store.Store, v *vault.Vault, key string, plain []byte) (uploaded, checked int, err error) {
	uploaded, err = createObject(ctx, s, v, key, plain)
	if err != nil {
		return 0, 0, err
	}
	return verifyCreated(ctx, s, v, key, plain, uploaded)
}

func createObject(ctx context.Context, s store.Store, v *vault.Vault, key string, plain []byte) (int, error) {
	stop := recordSpan(s, "seal")
	b, e := v.Seal(key, plain)
	stop()
	if e != nil {
		return 0, e
	}
	if e = s.PutNew(ctx, key, b); e == nil {
		return len(b), nil
	}
	if errors.Is(e, store.ErrExists) {
		return 0, nil
	}
	return 0, e
}

// The same authenticated readback applies to new and pre-existing objects.
func verifyCreated(ctx context.Context, s store.Store, v *vault.Vault, key string, plain []byte, uploaded int) (int, int, error) {
	got, n, e := checkedRead(ctx, s, v, key)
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

func encodePack(v *vault.Vault, chunks map[string][]byte, profile string) ([]byte, map[string]int64, int64, error) {
	return encodePackIndex(v, chunks, profile, nil)
}

func encodePackIndex(v *vault.Vault, chunks map[string][]byte, profile string, ordered *[]string) (pack []byte, index map[string]int64, saved int64, err error) {
	if len(chunks) == 0 || len(chunks) > maxItems {
		return nil, nil, 0, errors.New("invalid pack chunk count")
	}
	ids := slices.Sorted(maps.Keys(chunks))
	if ordered != nil {
		*ordered = ids
	}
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
	buf := make([]byte, 4, rawSize)
	copy(buf, "RPK1")
	chunkID := v.BatchID("chunk")
	index = make(map[string]int64, len(ids))
	total := 0
	for _, id := range ids {
		b := chunks[id]
		total += len(b)
		if !validID(id) || len(b) == 0 || len(b) > maxChunk || total > maxPackRaw || chunkID(b) != id {
			return nil, nil, 0, errors.New("invalid pack chunk")
		}
		pos := len(buf)
		buf = buf[:pos+36]
		enc, gain, e := frameInto(buf[len(buf):], b, profile)
		if e != nil {
			return nil, nil, 0, e
		}
		_, _ = hex.Decode(buf[pos:pos+32], []byte(id))
		binary.BigEndian.PutUint32(buf[pos+32:], uint32(len(enc)))
		buf = append(buf, enc...)
		saved += int64(gain)
		index[id] = int64(len(b))
	}
	return buf[:len(buf):len(buf)], index, saved, nil
}

func parsePack(v *vault.Vault, data []byte, id string) (map[string][]byte, error) {
	if len(data) < 4 || string(data[:4]) != "RPK1" || v.ID("pack", data) != id {
		return nil, errors.New("pack identity mismatch")
	}
	// Count the bounded record headers before allocating the map. A single
	// tiny first record is not a useful size estimate for mixed packs.
	count := 0
	for rest := data[4:]; len(rest) > 0; count++ {
		if count >= maxItems || len(rest) < 36 {
			return nil, errors.New("invalid pack header")
		}
		n := int64(binary.BigEndian.Uint32(rest[32:36]))
		if n > int64(len(rest)-36) || n > maxChunk+5 {
			return nil, errors.New("invalid encoded chunk length")
		}
		rest = rest[36+n:]
	}
	out := make(map[string][]byte, count)
	chunkID := v.BatchID("chunk")
	left := data[4:]
	total := 0
	for len(left) > 0 {
		var header [64]byte
		hex.Encode(header[:], left[:32])
		n := int64(binary.BigEndian.Uint32(left[32:36]))
		left = left[36:]
		b, e := unframe(left[:n:n], min(maxChunk, maxPackRaw-total))
		if e != nil {
			return nil, e
		}
		cid := chunkID(b)
		if len(b) == 0 || cid != string(header[:]) {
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

// encodePackIndex has already validated each 64-character lowercase
// hex key and sorted the keys to construct the pack. Reuse that ordering
// to produce exactly json.Marshal(index) without reflection or a second sort.
func orderedIndex(ids []string, index map[string]int64) []byte {
	buf := make([]byte, 1, 2+len(ids)*76)
	buf[0] = '{'
	for i, id := range ids {
		if i != 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, '"')
		buf = append(buf, id...)
		buf = append(buf, '"', ':')
		buf = strconv.AppendInt(buf, index[id], 10)
	}
	return append(buf, '}')
}

func writePack(ctx context.Context, s store.Store, v *vault.Vault, chunks map[string][]byte, profile string, stats *model.Stats) (string, map[string]int64, error) {
	p, err := uploadPack(ctx, s, v, chunks, profile)
	if err != nil {
		return "", nil, err
	}
	return p.verify(ctx, s, v, stats)
}

// A staged upload owns its encoded data until the mandatory readback.
// Never expose its index to the cache or a manifest before both checks.
type stagedUpload struct {
	id       string
	pack     []byte
	ids      []string
	index    map[string]int64
	saved    int64
	uploaded int
}

func uploadPack(ctx context.Context, s store.Store, v *vault.Vault, chunks map[string][]byte, profile string) (stagedUpload, error) {
	var p stagedUpload
	var err error
	stop := recordSpan(s, "pack_encode_compress")
	p.pack, p.index, p.saved, err = encodePackIndex(v, chunks, profile, &p.ids)
	stop()
	if err != nil {
		return stagedUpload{}, err
	}
	p.id = v.ID("pack", p.pack)
	p.uploaded, err = createObject(ctx, s, v, "packs/"+p.id, p.pack)
	return p, err
}

func (p stagedUpload) verify(ctx context.Context, s store.Store, v *vault.Vault, stats *model.Stats) (string, map[string]int64, error) {
	id, pack, index, ids, saved := p.id, p.pack, p.index, p.ids, p.saved
	up, down, e := verifyCreated(ctx, s, v, "packs/"+id, pack, p.uploaded)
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
	b := orderedIndex(ids, index)
	codec := "auto"
	if len(b) >= 128<<10 {
		codec = indexCompression
	}
	enc, _, e := frame(b, codec)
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
	return decodeIndex(b)
}

// decodeCanonicalIndex recognizes exactly the sorted, unescaped records
// written by json.Marshal. Anything else (including duplicate keys, legacy
// whitespace and unusual number encodings) must take the original decoder.
// The caller supplies an empty map. A partial result is never usable.
func decodeCanonicalIndex(b []byte, out map[string]int64) bool {
	if len(b) < 70 || b[0] != '{' {
		return false
	}
	b = b[1:]
	var previous string
	var total int64
	for len(b) >= 69 && len(out) < maxItems {
		if b[0] != '"' || b[65] != '"' || b[66] != ':' || b[67] < '1' || b[67] > '9' {
			return false
		}
		key := string(b[1:65])
		if !validID(key) || key <= previous {
			return false
		}
		b = b[67:]
		var size int64
		for len(b) > 0 && b[0] >= '0' && b[0] <= '9' {
			size = size*10 + int64(b[0]-'0')
			if size > maxChunk {
				return false
			}
			b = b[1:]
		}
		total += size
		if total > maxPackRaw || len(b) == 0 {
			return false
		}
		out[key], previous = size, key
		if b[0] == '}' {
			return len(b) == 1
		}
		if b[0] != ',' {
			return false
		}
		b = b[1:]
	}
	return false
}

func decodeIndex(b []byte) (map[string]int64, error) {
	// A compact record uses at least 69 bytes (a quoted 64-character ID,
	// colon, size and comma). Bound the estimate even for malformed input.
	out := make(map[string]int64, min(len(b)/69, maxItems))
	if decodeCanonicalIndex(b, out) {
		return out, nil
	}
	clear(out)
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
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
