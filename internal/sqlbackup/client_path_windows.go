//go:build windows

package sqlbackup

import "os/exec"

func trustedSQLExecutable(name string) (string, error) { return exec.LookPath(name) }
