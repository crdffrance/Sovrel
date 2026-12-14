//go:build !windows

package store

import "os"

func privilegedS3Process() (bool, error) { return os.Geteuid() == 0, nil }
