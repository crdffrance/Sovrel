//go:build !windows

package engine

import "io/fs"

func sourceReparseType(string, string, fs.FileInfo) (sourceReparse, error) {
	return ordinarySource, nil
}
