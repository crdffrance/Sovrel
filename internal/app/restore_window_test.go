package app

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestRestoreWindowBoundaries(t *testing.T) {
	ctx := context.Background()
	entries := make([]model.Entry, 2*restoreWindowSize)
	for i := range entries {
		entries[i] = model.Entry{Path: fmt.Sprintf("docs/T-%05d", i), Kind: "file", Size: int64(i)}
	}
	var first, second, filtered RestoreWindow
	if err := first.take(ctx, entries, 3, 0, true, ""); !errors.Is(err, errWindowFull) || !first.More || first.Next != (RestoreCursor{3, restoreWindowSize}) {
		t.Fatal(err, first.Next)
	}
	if err := second.take(ctx, entries, first.Next.Page, first.Next.Row, true, ""); !errors.Is(err, errWindowFull) || second.More || second.Next != (RestoreCursor{4, 0}) {
		t.Fatal(err, second.Next)
	}
	for i, e := range append(first.Entries, second.Entries...) {
		if e.Size != int64(i) || e.Path != entries[i].Path {
			t.Fatal("gap at", i)
		}
	}
	if err := filtered.take(ctx, entries, 0, 0, true, "t-08191"); err != nil || len(filtered.Entries) != 1 || filtered.Entries[0].Size != 8191 {
		t.Fatal(err, len(filtered.Entries))
	}
	for _, offset := range []int{-1, len(entries) + 1} {
		if filtered.take(ctx, entries, 0, offset, true, "") == nil {
			t.Fatal("invalid offset accepted")
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(filtered.take(cancelled, entries, 0, 0, true, ""), context.Canceled) {
		t.Fatal("cancellation lost")
	}
	var split RestoreWindow
	if split.take(ctx, entries[:1], 0, 0, false, "") != nil || !errors.Is(split.take(ctx, entries[1:restoreWindowSize], 1, 0, false, ""), errWindowFull) || !split.More || split.Next != (RestoreCursor{2, 0}) {
		t.Fatal(split.Next)
	}
}

func TestSignatureNoMissingPaths(t *testing.T) {
	var sig pathSignature
	for _, name := range []string{"a", "docs/Ça été.html", "年度/Résumé 🏡.txt", "été/e\u0301", "....."} {
		sig.add(name)
		key := RestoreSearchText(name)
		for i := range key {
			for j := i; j <= len(key); j++ {
				if !sig.possible(key[i:j]) {
					t.Fatal(name, i, j)
				}
			}
		}
	}
	if sig.possible("unlikely-xyz-9") {
		t.Fatal("not skipping negative page")
	}
	h := DesktopHistory{}.WithSearchIndex()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if h.index.remember(ctx, "page", []model.Entry{{Path: "x"}}) == nil {
		t.Fatal("ignored cancel")
	}
	if s, _ := h.index.get("page"); s != nil {
		t.Fatal("cached incomplete page")
	}
}
