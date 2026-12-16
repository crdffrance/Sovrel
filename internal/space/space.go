// Package space checks the capacity available to the current account.
package space

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
)

// Available reports bytes available to this process on an existing path.
func Available(path string) (uint64, error) { return free(path) }

// Check also supports destinations that have not yet been created.
func Check(path string, need uint64) error {
	dir := filepath.Clean(path)
	for {
		available, err := free(dir)
		if err == nil {
			return Require(path, available, need)
		}
		parent := filepath.Dir(dir)
		if !os.IsNotExist(err) || parent == dir {
			return fmt.Errorf("check free space on %q: %w", path, err)
		}
		dir = parent
	}
}

func Bytes(blocks, size uint64) uint64 {
	if size != 0 && blocks > math.MaxUint64/size {
		return math.MaxUint64
	}
	return blocks * size
}

func Require(path string, available, need uint64) error {
	if need > available {
		return fmt.Errorf("insufficient free space on %q: need %d bytes, %d available", path, need, available)
	}
	return nil
}
