package store

import (
	"context"
	"errors"
	"os"
	"path"
	"time"

	"golang.org/x/sys/windows"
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

func (l *localStore) replaceFile(ctx context.Context, src, dst string) error {
	// Keep the directory lock across retries. A short-lived reader without
	// FILE_SHARE_DELETE can prevent NTFS from replacing the target.
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := l.root.Rename(src, dst)
		if attempt >= 6 || !(errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond << attempt):
		}
	}
}
