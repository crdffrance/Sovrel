//go:build !windows

package engine

import (
	"context"
	"errors"

	"sovrel.local/sovrel/internal/model"
)

func prepareSourceRoots(_ context.Context, roots []model.Root, mode string, warn func(string)) ([]model.Root, string, func() error, error) {
	if mode == "required" {
		return nil, "", nil, errors.New("source snapshots are unavailable on this platform; use source_snapshots: off")
	}
	if mode == "auto" && warn != nil {
		warn("Source snapshots are unavailable on this platform; backing up live files.")
	}
	return roots, "live", func() error { return nil }, nil
}
