package maint

import (
	"bytes"
	"context"
	"errors"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Decode verified chunks directly into memory. Never launch a viewer or
// materialize a symlink, executable or archive path on the user's machine.
func Preview(ctx context.Context, s store.Store, v *vault.Vault, id, name string) ([]byte, error) {
	snap, err := engine.ReadSnapshot(ctx, s, v, id)
	if err != nil {
		return nil, err
	}
	selected, err := snapshotForSelection(snap, name)
	if err != nil {
		return nil, err
	}
	c, err := readSelectedCatalog(ctx, s, v, "", selected, 2)
	if err != nil {
		c, err = readCatalog(ctx, s, v, 2)
		if err != nil {
			return nil, err
		}
	}
	entries, err := c.validateEntries(selected)
	if err != nil {
		return nil, err
	}
	entry := entries[name]
	if entry == nil || entry.Kind != "file" || entry.Size < 0 || entry.Size > 1<<20 {
		return nil, errors.New("select a regular file up to 1 MiB")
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
