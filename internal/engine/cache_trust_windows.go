package engine

import "os"

func checkCacheDirBeforeCreate(_ string) error { return nil }

func checkCacheIndexForRead(_, _ string) error { return nil }

func prepareCacheIndex(_, path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}
