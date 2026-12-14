//go:build darwin

package app

import (
	"errors"
	"os/exec"
	"strings"
)

// POSIX mode bits do not include macOS access control entries. Refuse an
// extended ACL on any path used by a persistent root service.
func macRootPathHasExtendedACL(path string) (bool, error) {
	output, err := exec.Command("/bin/ls", "-lde", path).Output()
	if err != nil {
		return false, err
	}
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	if len(lines) != 1 {
		return true, nil
	}
	fields := strings.Fields(lines[0])
	if len(fields) == 0 {
		return false, errors.New("could not read macOS path permissions")
	}
	return strings.Contains(fields[0], "+"), nil
}
