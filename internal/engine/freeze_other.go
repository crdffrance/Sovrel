//go:build !windows

package engine

import (
	"context"
	"errors"
	"sovrel.local/sovrel/internal/model"
)

func snapshotSources(context.Context, []model.Root) ([]model.Root, func(context.Context) error, func() error, error) {
	return nil, nil, nil, errors.New("VSS requires Windows")
}
