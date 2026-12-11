package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"
)

var errScheduledBackupCancelled = errors.New("scheduled backup cancelled")

func backupCancellationName(id string) string { return "cancel-backup-" + id }

// RequestScheduledBackupCancellation targets the run reported by ReadDesktopPlan.
func RequestScheduledBackupCancellation(config, id string) error {
	if id == "" {
		return errors.New("the running agent does not support cancelling this backup")
	}
	if len(id) > 128 || strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return errors.New("invalid scheduled backup identifier")
	}
	c, err := readConfig(config)
	if err != nil {
		return err
	}
	state, err := readDaemonState(c.CacheDir)
	if err != nil {
		return err
	}
	running, err := daemonRunning(c.CacheDir)
	if err != nil {
		return err
	}
	if !running || state.Running != "backup" || state.BackupID != id {
		return errors.New("this scheduled backup is no longer running")
	}

	root, err := os.OpenRoot(c.CacheDir)
	if err != nil {
		return err
	}
	defer root.Close()
	name := backupCancellationName(id)
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		info, err := root.Lstat(name)
		if err == nil && info.Mode().IsRegular() {
			return nil // another request already marked the same run
		}
		return errors.New("could not create the backup cancellation request")
	}
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		_ = root.Remove(name)
		return err
	}
	// If the run finished while the request was being written, clean up its marker.
	if current, err := readDaemonState(c.CacheDir); err == nil && current.BackupID != id {
		_ = root.Remove(name)
	}
	return nil
}

// The marker carries no data and applies only to the exact run visible to the
// desktop. The worker never opens it or follows a link to read a request.
func watchBackupCancellation(parent context.Context, cache, id string) (context.Context, func()) {
	root, err := os.OpenRoot(cache)
	if err != nil {
		return parent, func() {}
	}
	ctx, cancel := context.WithCancelCause(parent)
	done := make(chan struct{})
	name := backupCancellationName(id)
	go func() {
		defer close(done)
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			if info, err := root.Lstat(name); err == nil && info.Mode().IsRegular() {
				cancel(errScheduledBackupCancelled)
				_ = root.Remove(name)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return ctx, func() {
		cancel(nil)
		<-done
		_ = root.Remove(name)
		_ = root.Close()
	}
}
