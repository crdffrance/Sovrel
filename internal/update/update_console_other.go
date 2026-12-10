//go:build !windows

package update

import "os/exec"

func hideUpdateConsole(*exec.Cmd) {}
