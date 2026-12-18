package update

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestConsoleCompatibilityBeforeSwap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fixture")
	}
	dir := t.TempDir()
	policy, stage := filepath.Join(dir, "policy"), filepath.Join(dir, "sovrel")
	write := func(path, s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(policy, "stable")
	granted := true
	denied := errors.New("grant changed")
	c := Client{paired: true, beforeInstall: policyCheck(policy, "stable", func() error {
		if !granted {
			return denied
		}
		return nil
	})}
	fakeExecutable(t, stage, "v0.5.0")
	if !errors.Is(c.preflight(t.Context(), stage), ErrAgentIncompatible) {
		t.Fatal("ordinary CLI would disconnect the agent")
	}
	write(stage, "#!/bin/sh\n[ \"$1\" = --console-protocol ] && echo "+AgentProtocol+"\n")
	if err := c.preflight(t.Context(), stage); err != nil {
		t.Fatal(err)
	}
	granted = false
	if !errors.Is(c.preflight(t.Context(), stage), denied) {
		t.Fatal("ignored local revocation")
	}
	granted = true
	for _, policyValue := range []string{"off", "preview"} {
		write(policy, policyValue)
		if c.preflight(t.Context(), stage) == nil {
			t.Fatal("ignored policy change")
		}
	}
}
