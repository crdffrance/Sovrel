//go:build !windows

package app

import (
	"fmt"
	"os"
	"strings"
	"syscall"
)

func ownedConsoleFile(i os.FileInfo) bool {
	st, ok := i.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1 && int(st.Uid) == os.Geteuid()
}
func treeIdentity(p string, i os.FileInfo) (string, error) {
	st, ok := i.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errPolicy
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
}
func sameTree(id, p string, i os.FileInfo) bool {
	st, ok := i.Sys().(*syscall.Stat_t)
	return ok && strings.HasPrefix(id, fmt.Sprintf("%d:", st.Dev)) && (!i.Mode().IsRegular() || st.Nlink == 1)
}
