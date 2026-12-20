//go:build !windows

package app

import (
	"io"
	"os"

	"github.com/mattn/go-isatty"
	"golang.org/x/sys/unix"
)

func prepareTerminal(io.Writer) func() { return func() {} }
func supportsANSI(f *os.File) bool     { return isatty.IsTerminal(f.Fd()) }

func terminalColumns(f *os.File) int {
	if ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ); err == nil {
		return int(ws.Col)
	}
	return 0
}
