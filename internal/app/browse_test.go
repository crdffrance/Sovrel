package app

import (
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestArchiveListingAcrossPages(t *testing.T) {
	for _, recursive := range []bool{false, true} {
		list := archiveListing{dir: "docs", recursive: recursive}
		page := []model.Entry{
			{Path: "docs/x", Kind: "dir"},
			{Path: "docs/x/file", Kind: "file", Size: 12, Chunks: []string{"chunk"}},
			{Path: "docs-old/unrelated", Kind: "file"},
		}
		if err := list.page(page); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if err := list.print(&out, model.Snapshot{}); err == nil || out.Len() != 0 {
			t.Fatal("missing parent allowed output")
		}
		clear(page)
		if err := list.page([]model.Entry{{Path: "docs", Kind: "dir"}}); err != nil {
			t.Fatal(err)
		}
		if err := list.print(&out, model.Snapshot{SkippedSourceEntries: 1}); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if !strings.Contains(got, "partial backup") || !strings.Contains(got, `"docs/x"`) || strings.Contains(got, "docs-old") || strings.Contains(got, "file\t12\t\"docs/x/file\"") != recursive {
			t.Fatal(got)
		}
	}
}
