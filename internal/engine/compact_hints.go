package engine

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// Only for disposable g3 pages. The authenticated payload expands to exactly
// the same records as g1 before applying sparse overlays or checking stamps.
// Keep both full keyed IDs, delta-code the six counters and repeat a pack
// only when all 32 bytes match. Do not retain any state across pages.
func compressHints(raw []byte) []byte {
	out := make([]byte, 1, 1+len(raw))
	out[0] = 1
	var prev [6]uint64
	var pack [32]byte
	for row := raw; len(row) > 0; row = row[hintRecordBytes:] {
		out = append(out, row[:32]...)
		for j, old := range prev {
			x := binary.LittleEndian.Uint64(row[32+8*j:])
			out = binary.AppendVarint(out, int64(x-old))
			prev[j] = x
		}
		flags := row[80]
		same := bytes.Equal(pack[:], row[113:hintRecordBytes])
		if same {
			flags |= 128
		}
		out = append(out, flags)
		out = append(out, row[81:113]...)
		if !same {
			copy(pack[:], row[113:hintRecordBytes])
			out = append(out, pack[:]...)
		}
		if len(out) > len(raw) {
			return append([]byte{0}, raw...)
		}
	}
	return out
}

var errCompactHints = errors.New("invalid compact local cache page")

func expandHints(src []byte) ([]byte, error) {
	const limit = smallBatchSize * hintRecordBytes
	if len(src) < 2 || len(src) > limit+1 {
		return nil, errCompactHints
	}
	if src[0] == 0 {
		if (len(src)-1)%hintRecordBytes != 0 {
			return nil, errCompactHints
		}
		return src[1:], nil
	}
	if src[0] != 1 {
		return nil, errCompactHints
	}
	var prev [6]uint64
	var pack [32]byte
	out := make([]byte, 0, limit)
	for src = src[1:]; len(src) > 0; {
		if len(out) == limit || len(src) < 32 {
			return nil, errCompactHints
		}
		out = append(out, src[:32]...)
		src = src[32:]
		for j := range prev {
			d, n := binary.Varint(src)
			if n <= 0 {
				return nil, errCompactHints
			}
			src = src[n:]
			prev[j] += uint64(d)
			out = binary.LittleEndian.AppendUint64(out, prev[j])
		}
		if len(src) < 33 {
			return nil, errCompactHints
		}
		flags := src[0]
		out = append(out, flags&127)
		out = append(out, src[1:33]...)
		src = src[33:]
		if flags&128 == 0 {
			if len(src) < 32 {
				return nil, errCompactHints
			}
			copy(pack[:], src[:32])
			src = src[32:]
		}
		out = append(out, pack[:]...)
	}
	return out, nil
}
