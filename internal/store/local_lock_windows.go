package store

import (
	"context"
	"errors"
	"os"
	"path"
	"time"

	"sovrel.local/sovrel/internal/filelock"
)

const localLockName = ".sovrel-local-lock"

func (l *localStore) lockDir(ctx context.Context, dir string) (*os.File, error) {
	file, err := l.root.OpenFile(path.Join(dir, localLockName), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = filelock.Lock(file)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, filelock.ErrBusy) {
			file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}
