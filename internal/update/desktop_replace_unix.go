//go:build !windows

package update

import "os"

func replaceDesktopExecutable(source, target string) error {
	return os.Rename(source, target)
}
