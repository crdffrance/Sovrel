//go:build !linux && !darwin

package engine

import (
	"io/fs"
	"os"
)

// These platforms use the ordinary selection estimate.
func (s sourceDirectoryFS) countChildren(f *os.File, _ *os.Root, _ string, _ func(string, fs.FileInfo, error) error, _ fs.WalkDirFunc) error {
	f.Close()
	return fs.ErrInvalid
}
