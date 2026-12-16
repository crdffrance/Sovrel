//go:build !windows

package store

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"sovrel.local/sovrel/internal/privatefile"
)

func trustedProfile(st os.FileInfo) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(sys.Uid) == os.Geteuid()
}
func remoteTool() (string, error) {
	for _, name := range []string{"/usr/bin/rclone", "/usr/local/bin/rclone", "/opt/homebrew/bin/rclone"} {
		tool, err := filepath.EvalSymlinks(name)
		if err != nil || privatefile.CheckRootPathForWrite(filepath.Dir(tool)) != nil {
			continue
		}
		st, err := os.Lstat(tool)
		if err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0111 != 0 && (os.Geteuid() != 0 || trustedProfile(st) && st.Mode().Perm()&0022 == 0) {
			return tool, nil
		}
	}
	return "", errors.New("install rclone in a trusted system directory for this account")
}
func remoteProcess(*exec.Cmd) {}
