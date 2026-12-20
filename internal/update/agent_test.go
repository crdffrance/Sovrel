package update

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"sovrel.local/sovrel/internal/filelock"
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

func TestAutomaticUpdateProtectsNewInodeUntilHealthCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("single protected profile on Windows")
	}
	dir := t.TempDir()
	stage, installed := filepath.Join(dir, "stage"), filepath.Join(dir, "cli")
	if err := os.WriteFile(stage, []byte("#!/bin/sh\n[ \"$1\" = --console-protocol ] && echo "+AgentProtocol+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := Client{paired: true}
	lease, err := c.guardSwap(t.Context(), stage)
	if err != nil || lease == nil {
		t.Fatal("no staged lock", err)
	}
	if err = os.Rename(stage, installed); err != nil {
		t.Fatal(err)
	}
	consumer, err := os.Open(installed)
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	if err = filelock.ProbeShared(consumer); !errors.Is(err, filelock.ErrBusy) {
		t.Fatal("new CLI available before final checks", err)
	}
	if err = lease.Close(); err != nil {
		t.Fatal(err)
	}
	if err = filelock.ProbeShared(consumer); err != nil {
		t.Fatal("lock leaked", err)
	}
}
