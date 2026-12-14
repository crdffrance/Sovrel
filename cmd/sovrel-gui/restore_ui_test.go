package main

import (
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestRestoreSafetyMessage(t *testing.T) {
	plain := restoreSafetyMessage(model.Snapshot{}, false)
	if !strings.Contains(plain, "readable in the destination") || !strings.Contains(plain, "will not overwrite existing files") {
		t.Fatalf("new restore did not explain its effects: %q", plain)
	}
	if strings.Contains(plain, "interrupted") || strings.Contains(plain, "partial") {
		t.Fatalf("new restore showed unrelated warnings: %q", plain)
	}
	partial := restoreSafetyMessage(model.Snapshot{SkippedLockedFiles: 1, SkippedSourceEntries: 2}, true)
	for _, expected := range []string{"interrupted restore", "partial", "3 source entries", "cannot be restored"} {
		if !strings.Contains(partial, expected) {
			t.Fatalf("resumed partial restore omitted %q: %q", expected, partial)
		}
	}
	if strings.Contains(partial, "will not overwrite existing files") {
		t.Fatalf("resumed restore claimed it uses an empty folder: %q", partial)
	}
}
