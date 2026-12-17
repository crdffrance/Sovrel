package main

import (
	"testing"

	"github.com/go-text/typesetting/font/opentype/tables"
)

// Fyne indexes system fonts before the first window can be drawn. An Intel
// macOS installer run encountered a font with loca offsets but no glyf data.
func TestFirstRunIncompleteSystemFont(t *testing.T) {
	if _, err := tables.ParseGlyf(nil, []uint32{0, 68}); err == nil {
		t.Fatal("expected a missing glyph table to be rejected")
	}
}
