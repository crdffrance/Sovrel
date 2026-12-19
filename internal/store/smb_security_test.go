package store

import (
	"context"
	"errors"
	"github.com/hirochachacha/go-smb2/v2/x/protocol"
	"os"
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

func TestSMBObjectError(t *testing.T) {
	missing := &protocol.ResponseError{Code: smbNoSuchFile}
	if !smbObjectMissing(&os.PathError{Err: errors.Join(missing, missing, missing)}) || smbObjectMissing(errors.Join(os.ErrNotExist, os.ErrPermission)) {
		t.Fatal("incorrect compound status handling")
	}
	mixed := errors.Join(errors.New("invalid signature"), &protocol.ResponseError{Code: smbNoSuchFile})
	if errors.Is(smbObjectError(&os.PathError{Err: mixed}), os.ErrNotExist) {
		t.Fatal("mixed error hidden as missing object")
	}
	for _, code := range []uint32{0xc000000f, 0xc0000022, smbLogonFailure, smbBadNetworkName} {
		cause := &protocol.ResponseError{Code: code}
		err := smbObjectError(&os.PathError{Op: "open", Path: "recovery-v1", Err: cause})
		if errors.Is(err, os.ErrNotExist) != (code == 0xc000000f) || !errors.Is(err, cause) {
			t.Fatalf("incorrect mapping for %x", code)
		}
	}
}
