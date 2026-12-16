package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
)

const secretTool = "/usr/bin/secret-tool"

func nativeCredentials() recoveryCredentials {
	if s, e := os.Stat(secretTool); e == nil && s.Mode().IsRegular() && s.Mode().Perm()&0111 != 0 {
		return systemCredentials{}
	}
	return nil
}
func secretCommand(ctx context.Context, verb, id string) *exec.Cmd {
	args := []string{verb}
	if verb == "store" {
		args = append(args, "--label=CRDF Sovrel recovery")
	}
	return exec.CommandContext(ctx, secretTool, append(args, "application", "fr.crdf.sovrel", "recovery", id)...)
}
func (systemCredentials) load(ctx context.Context, id string) (string, error) {
	b, err := secretCommand(ctx, "lookup", id).Output()
	defer clear(b)
	if err != nil || len(b) > 4097 {
		return "", errRecoveryKeyring
	}
	return strings.TrimSuffix(string(b), "\n"), nil
}
func (systemCredentials) save(ctx context.Context, id, value string) error {
	c := secretCommand(ctx, "store", id)
	c.Stdin = strings.NewReader(value)
	return c.Run()
}
func (systemCredentials) forget(ctx context.Context, id string) error {
	return secretCommand(ctx, "clear", id).Run()
}
