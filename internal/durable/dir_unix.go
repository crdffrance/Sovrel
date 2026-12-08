//go:build !windows

package durable

import "os"

func SyncDirectory(dir *os.File) error { return dir.Sync() }
