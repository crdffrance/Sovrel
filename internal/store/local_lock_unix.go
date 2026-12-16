//go:build !windows

package store

import (
	"context"
	"errors"
	"os"
	"time"

	"sovrel.local/sovrel/internal/filelock"
)

func (l *localStore) lockDir(ctx context.Context, dir string) (*os.File, error) {
	d, err := l.root.Open(dir)
	if err != nil {
		return nil, err
	}
	for {
		err = filelock.Lock(d)
		if err == nil {
			return d, nil
		}
		if !errors.Is(err, filelock.ErrBusy) {
			d.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			d.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (l *localStore) replaceFile(ctx context.Context, src, dst string) error {
	return l.root.Rename(src, dst)
}
