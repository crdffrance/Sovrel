package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/privatefile"
)

// The default queue belongs to the plan cache, outside the per-repository
// directory. An administrator can instead share a pre-created flock file
// with other plans and external exporters. Never unlink the queue inode.
func waitSQLSlot(ctx context.Context, cache, shared string, log *runLog) (func(), error) {
	path := shared
	if path == "" {
		path = filepath.Join(cache, "sql-export.lock")
	} else if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Ext(path) != ".lock" {
		return nil, errors.New("sql_export_lock must be an absolute path to an existing .lock file")
	}
	if err := privatefile.CheckRootPathForWrite(filepath.Dir(path)); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && shared == "" {
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if e == nil {
			if e = f.Close(); e != nil {
				return nil, e
			}
		} else if !errors.Is(e, os.ErrExist) {
			return nil, e
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0 {
		return nil, errors.New("SQL export queue requires a regular file protected against other writers")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	acquired := false
	defer func() {
		if !acquired {
			f.Close()
		}
	}()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("SQL export queue changed on open")
	}
	start := time.Now()
	var reported time.Time
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		err = filelock.Lock(f)
		if err == nil {
			break
		}
		if !errors.Is(err, filelock.ErrBusy) {
			return nil, err
		}
		if time.Since(reported) >= time.Minute {
			log.info("Waiting for another SQL export to finish (%s elapsed). No database connection opened.", time.Since(start).Round(time.Second))
			reported = time.Now()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, current) {
		return nil, fmt.Errorf("SQL export queue %q replaced while waiting", path)
	}
	if !reported.IsZero() {
		log.info("SQL export queue wait: %s.", time.Since(start).Round(time.Millisecond))
	}
	acquired = true
	return sync.OnceFunc(func() { f.Close() }), nil
}
