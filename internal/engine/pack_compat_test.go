package engine

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"math/rand"
	"slices"
	"testing"
)

func TestPackCompatibility(t *testing.T) {
	v := setup(t).vault
	rng := rand.New(rand.NewSource(25))
	chunks := map[string][]byte{}
	for _, size := range []int{1, 32, 33, 256, 2048, 98304, maxChunk} {
		b := make([]byte, size)
		rng.Read(b)
		chunks[v.ID("chunk", b)] = b
		b = bytes.Repeat([]byte("X"), size)
		chunks[v.ID("chunk", b)] = b
	}
	for _, profile := range []string{"off", "auto", "fast", "balanced"} {
		t.Run(profile, func(t *testing.T) {
			// Assemble the original v1 wire representation using standalone frames.
			var ref bytes.Buffer
			ref.WriteString("RPK1")
			var saved int64
			for _, id := range slices.Sorted(maps.Keys(chunks)) {
				key, err := hex.DecodeString(id)
				if err != nil {
					t.Fatal(err)
				}
				enc, gain, err := frame(chunks[id], profile)
				if err != nil {
					t.Fatal(err)
				}
				ref.Write(key)
				ref.Write(binary.BigEndian.AppendUint32(nil, uint32(len(enc))))
				ref.Write(enc)
				saved += int64(gain)
			}
			pack, index, gain, err := encodePack(v, chunks, profile)
			if err != nil || !bytes.Equal(pack, ref.Bytes()) || gain != saved || len(index) != len(chunks) {
				t.Fatalf("v1 encoding mismatch: %v", err)
			}
			decoded, err := parsePack(v, ref.Bytes(), v.ID("pack", pack))
			if err != nil || len(decoded) != len(chunks) {
				t.Fatalf("v1 decoding: %v", err)
			}
			for id, b := range chunks {
				if !bytes.Equal(decoded[id], b) || index[id] != int64(len(b)) {
					t.Fatal("chunk or length mismatch")
				}
				if profile == "off" && cap(decoded[id]) != len(b) {
					t.Fatal("raw slice reaches next record")
				}
			}
		})
	}
}

func TestPackMalformed(t *testing.T) {
	v := setup(t).vault
	b := []byte("example")
	pack, _, _, err := encodePack(v, map[string][]byte{v.ID("chunk", b): b}, "off")
	if err != nil {
		t.Fatal(err)
	}
	badKey, badPayload, badLength := bytes.Clone(pack), bytes.Clone(pack), bytes.Clone(pack)
	badKey[4] ^= 1
	badPayload[len(pack)-1] ^= 1
	binary.BigEndian.PutUint32(badLength[36:], ^uint32(0))
	for _, data := range [][]byte{badKey, badPayload, badLength, pack[:4], pack[:39], pack[:len(pack)-1], append(bytes.Clone(pack), 0), append(bytes.Clone(pack), pack[4:]...)} {
		// Exercise the inner checks even when the outer ID matches.
		if _, err := parsePack(v, data, v.ID("pack", data)); err == nil {
			t.Fatal("malformed pack accepted")
		}
	}
	if _, err := parsePack(v, pack, v.ID("pack", badPayload)); err == nil {
		t.Fatal("incorrect pack ID accepted")
	}
}
