package engine

import (
	"testing"

	"sovrel.local/sovrel/internal/model"
)

type pageHintStore struct {
	*indexBenchStore
	hint bool
}

func (s *pageHintStore) PreferPageRead() bool { return s.hint }

func TestPageReuseAuthenticatesBeforeSkippingPut(t *testing.T) {
	f := setup(t)
	s := &pageHintStore{indexBenchStore: &indexBenchStore{objects: make(map[string][]byte)}}
	w := &writer{s: &uploadTiming{Store: s}, v: f.vault, opt: f.opt}
	publish := func() pageResult { return w.publishPage(t.Context(), []model.Entry{{Kind: "dir", Path: "data"}}) }
	first := publish()
	if first.err != nil || first.up == 0 || first.down == 0 || s.puts != 1 || s.gets != 1 {
		t.Fatalf("initial page %+v", first)
	}
	s.hint = true
	duplicate := publish()
	if duplicate.err != nil || duplicate.id != first.id || duplicate.up != 0 || duplicate.down != first.down || s.puts != 1 || s.gets != 2 {
		t.Fatalf("reuse %+v", duplicate)
	}
	key := "pages/" + first.id
	delete(s.objects, key)
	repaired := publish()
	if repaired.err != nil || repaired.id != first.id || repaired.up == 0 || repaired.down == 0 || s.puts != 2 || s.gets != 4 {
		t.Fatalf("repair %+v", repaired)
	}
	wrong, err := f.vault.Seal(key, []byte("different"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{wrong, []byte("invalid")} {
		s.objects[key] = bad
		result := publish()
		if result.err == nil || result.up != 0 || s.puts != 2 {
			t.Fatalf("accepted or overwrote a bad page %+v", result)
		}
	}
}
