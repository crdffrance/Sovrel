package store

import (
	"context"
	"strings"
	"testing"
)

func TestListSMBKeysRejectsReparseDirectoryBeforeRecursing(t *testing.T) {
	var visited []string
	_, err := listSMBKeys(context.Background(), "packs/", func(_ context.Context, dir string) ([]smbDirectoryEntry, error) {
		visited = append(visited, dir)
		switch dir {
		case ".":
			return []smbDirectoryEntry{{name: "packs", directory: true}}, nil
		case "packs":
			return []smbDirectoryEntry{{name: "loop", directory: true, reparse: true}}, nil
		default:
			t.Fatalf("followed SMB reparse directory %q", dir)
			return nil, nil
		}
	})
	if err == nil || !strings.Contains(err.Error(), "reparse-point directory") {
		t.Fatalf("expected reparse directory error, got %v", err)
	}
	if len(visited) != 2 {
		t.Fatalf("expected to inspect only the root and packs directories, visited %v", visited)
	}
}
