package app

import (
	"io"
	"os"
	"strings"
)

const (
	cyan       = "\033[1;36m"
	green      = "\033[1;32m"
	yellow     = "\033[1;33m"
	red        = "\033[1;31m"
	magenta    = "\033[35m"
	resetStyle = "\033[0m"
)

type terminalColors bool

type terminalMode struct {
	terminal bool
	colors   terminalColors
}

// Detect each stream independently. A user may redirect the JSON report
// to a file while watching progress in a terminal, or vice versa.
func modeFor(out io.Writer) terminalMode {
	f, ok := out.(*os.File)
	if !ok || strings.EqualFold(os.Getenv("TERM"), "dumb") || !supportsANSI(f) {
		return terminalMode{}
	}
	return terminalMode{terminal: true, colors: terminalColors(os.Getenv("NO_COLOR") == "")}
}

func (c terminalColors) paint(style, text string) string {
	if !c {
		return text
	}
	return style + text + resetStyle
}

func (c terminalColors) help() string {
	title := "sovrel " + Version
	if !c {
		return title + usage
	}
	lines := strings.Split(usage, "\n")
	for i, line := range lines {
		if entry, ok := strings.CutPrefix(line, "  "); ok {
			// Continuation lines have deeper indentation.
			if cmd, rest, found := strings.Cut(entry, " "); found && cmd != "" {
				lines[i] = "  " + c.paint(cyan, cmd) + " " + rest
			}
		}
	}
	return c.paint(cyan, title) + strings.Join(lines, "\n")
}
