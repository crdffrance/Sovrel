//go:build darwin

package sqlbackup

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

func checkSQLClientACL(path string) error {
	for current := path; ; current = filepath.Dir(current) {
		output, err := exec.Command("/bin/ls", "-lde", current).Output()
		if err != nil {
			return fmt.Errorf("inspect SQL client ACL on %s: %w", current, err)
		}
		fields := strings.Fields(string(output))
		if len(fields) == 0 || strings.Contains(fields[0], "+") {
			return fmt.Errorf("refusing SQL client path with an ACL: %s", current)
		}
		if current == string(filepath.Separator) {
			return nil
		}
	}
}
