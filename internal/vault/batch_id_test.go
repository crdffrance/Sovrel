package vault

import (
	"bytes"
	"testing"
)

func TestBatchID(t *testing.T) {
	v := &Vault{idKey: bytes.Repeat([]byte{7}, 32)}
	for _, domain := range []string{"chunk", "cache-path", "pack", ""} {
		t.Run(domain, func(t *testing.T) {
			t.Parallel()
			id := v.BatchID(domain)
			other := v.BatchID("other")
			for _, n := range []int{0, 1, 32, 55, 64, 65, 2048, 1 << 20, 3, 1, 0} {
				data := bytes.Repeat([]byte{byte(n)}, n)
				got := id(data)
				if other(data) != v.ID("other", data) || got != v.ID(domain, data) || got != id(data) {
					t.Fatalf("incompatible ID for %d bytes", n)
				}
			}
		})
	}
}
