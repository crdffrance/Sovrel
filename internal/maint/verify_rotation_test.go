package maint

import (
	"sovrel.local/sovrel/internal/model"
	"testing"
)

func TestSampleRotationAcrossDecodedPages(t *testing.T) {
	for _, size := range []int64{5, 17 << 20} {
		var p pageSamples
		first := []model.Entry{{Kind: "file", Size: 2, Chunks: []string{"old"}}, {Kind: "file", Size: size, Chunks: []string{"a", "b"}}}
		first[0].Size = size
		p.count(first, 1)
		first[1].Chunks[1] = "changed"
		p.count([]model.Entry{{Kind: "file", Size: size, Chunks: []string{"new"}}}, 1)
		got, err := p.selectEntry(t.Context(), nil, nil, "", 1)
		if err != nil || len(got) != 1 || got[0].Size != size || len(got[0].Chunks) == 0 || got[0].Chunks[len(got[0].Chunks)-1] != "b" || (size > 16<<20) != (len(got[0].Chunks) == 1) {
			t.Fatal(got, err)
		}
	}
}
