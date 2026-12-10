//go:build !windows

package engine

import "os"

func openedFileCacheStamp(_ *os.File, _ bool, _ fileStamp) (fileStamp, func()) {
	return fileStamp{}, nil
}
