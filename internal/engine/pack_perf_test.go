package engine

import (
	"fmt"
	"math/rand"
	"testing"
)

func BenchmarkPackRoundTrip(b *testing.B) {
	for _, size := range []int{32, 2048, 96 << 10, 1 << 20} {
		for _, compressible := range []bool{false, true} {
			if compressible && size == 32 {
				continue
			}
			b.Run(fmt.Sprintf("%d/text=%t", size, compressible), func(b *testing.B) {
				f := setup(b)
				v := f.vault
				chunks := map[string][]byte{}
				random := rand.New(rand.NewSource(42))
				count := min(maxItems, targetPack/size)
				for range count {
					data := make([]byte, size)
					if compressible {
						random.Read(data[:32])
						for j := 32; j < size; j++ {
							data[j] = data[j%32]
						}
					} else {
						random.Read(data)
					}
					chunks[v.ID("chunk", data)] = data
				}
				pack, _, _, err := encodePack(v, chunks, "auto")
				if err != nil {
					b.Fatal(err)
				}
				id := v.ID("pack", pack)
				b.Run("parse", func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(int64(size * count))
					for b.Loop() {
						m, err := parsePack(v, pack, id)
						if err != nil || len(m) != count {
							b.Fatal(err)
						}
					}
				})
				b.Run("encode", func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(int64(size * count))
					for b.Loop() {
						_, m, _, err := encodePack(v, chunks, "auto")
						if err != nil || len(m) != count {
							b.Fatal(err)
						}
					}
				})
			})
		}
	}
}
