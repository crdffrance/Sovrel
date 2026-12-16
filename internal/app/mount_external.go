//go:build !darwin || !cgo

package app

import (
	"context"
	"fmt"
	"net/http"
	"sovrel.local/sovrel/internal/store"
)

const nativeMount = false

func nativeVolumeAuth(http.ResponseWriter, *http.Request, string) bool { return false }
func runVolume(ctx context.Context, address, token, path string) error {
	cmd, err := store.MountCommand(ctx, address, token, path)
	if err != nil {
		return err
	}
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("check rclone mount support and install WinFsp or FUSE for your platform: %w", err)
	}
	return nil
}
