package engine

import (
	"errors"
	"os"
	"path/filepath"
)

// Use the same exclusion set (including credential aliases) as the walker.
func CheckSQLiteSource(path string, excluded []string) (os.FileInfo, error) {
	guard, err := protect(excluded)
	if err != nil {
		return nil, err
	}
	var src os.FileInfo
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		name := path + suffix
		info, e := os.Lstat(name)
		if suffix != "" && os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		real, e := filepath.EvalSymlinks(name)
		if e != nil {
			return nil, e
		}
		if !info.Mode().IsRegular() || guard.contains(name, info) || guard.contains(real, info) {
			return nil, errors.New("SQLite source or companion is protected or not a regular file")
		}
		if suffix == "" {
			src = info
		}
	}
	return src, nil
}
