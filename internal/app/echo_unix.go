//go:build !windows

package app

import (
	"os"
	"os/exec"
)

func hideEcho() (func(), error) {
	command := exec.Command("/bin/stty", "-echo")
	command.Stdin = os.Stdin
	if err := command.Run(); err != nil {
		return nil, err
	}
	return func() {
		command := exec.Command("/bin/stty", "echo")
		command.Stdin = os.Stdin
		_ = command.Run()
	}, nil
}
