//go:build !windows

package app

import (
	"io"
	"os"

	"github.com/mattn/go-isatty"
)

func prepareTerminal(io.Writer) func() { return func() {} }
func supportsANSI(f *os.File) bool     { return isatty.IsTerminal(f.Fd()) }
