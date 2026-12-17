//go:build !linux

package app

import (
	"context"
	"errors"
	"io"
)

func migrateAgent(_ context.Context, _ string, _ []string, _ io.Writer) error {
	return errors.New("agent migrate is for Linux systemd installations only")
}
