package maint

import (
	"bytes"
	"context"
	"errors"

	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Decode verified chunks directly into memory. Never launch a viewer or
// materialize a symlink, executable or archive path on the user's machine.
func Preview(ctx context.Context, s store.Store, v *vault.Vault, id, name string) ([]byte, error) {
	snap, entries, err := readRestoreTree(ctx, s, v, id, 2, true, func(p string) bool { return p == name })
	if err != nil {
		return nil, err
	}
	entry := entries[name]
	if entry == nil || entry.Kind != "file" || entry.Size < 0 || entry.Size > 1<<20 {
		return nil, errors.New("select a regular file up to 1 MiB")
	}
	// Preview only needs sizes for this file, including on legacy snapshots.
	c, err := restoreCatalog(ctx, s, v, snap, entries, "", 2, false)
	if err != nil {
		return nil, err
	}
	r := newBlockReader(s, v, c, 2)
	var out bytes.Buffer
	if err = r.writeFile(ctx, &out, *entry, &restoreProgress{}); err != nil {
		return nil, err
	}
	if int64(out.Len()) != entry.Size {
		return nil, errors.New("preview size mismatch")
	}
	return out.Bytes(), nil
}
