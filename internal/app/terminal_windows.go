package app

import (
	"io"
	"os"

	"github.com/mattn/go-isatty"
	"golang.org/x/sys/windows"
)

// Enable ANSI only for the lifetime of the command. Older consoles that
// reject the mode change get plain logs instead of raw escape sequences.
func prepareTerminal(out io.Writer) func() {
	if f, ok := out.(*os.File); ok {
		h := windows.Handle(f.Fd())
		var mode uint32
		if windows.GetConsoleMode(h, &mode) == nil && mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING == 0 {
			if windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil {
				return func() { _ = windows.SetConsoleMode(h, mode) }
			}
		}
	}
	return func() {}
}

func supportsANSI(f *os.File) bool {
	var mode uint32
	if windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil {
		return mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING != 0
	}
	return isatty.IsCygwinTerminal(f.Fd())
}

func terminalColumns(f *os.File) int {
	var info windows.ConsoleScreenBufferInfo
	if windows.GetConsoleScreenBufferInfo(windows.Handle(f.Fd()), &info) == nil {
		return int(info.Window.Right) - int(info.Window.Left) + 1
	}
	return 0
}
