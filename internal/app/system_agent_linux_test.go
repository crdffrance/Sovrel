package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxAgentIdentity(t *testing.T) {
	for _, name := range []string{"sovrel", "root"} {
		data, err := linuxAgentUnit(name)
		if err != nil {
			t.Fatal(err)
		}
		unit := string(data)
		if !strings.Contains(unit, "\nUser="+name+"\nGroup="+name+"\n") || !strings.Contains(unit, "NoNewPrivileges=true") {
			t.Fatal(unit)
		}
		if strings.Contains(unit, "StateDirectory=") {
			t.Fatal("unexpected state directory ownership policy")
		}
	}
	if _, err := linuxAgentUnit("invalid"); err == nil {
		t.Fatal("accepted unsupported account")
	}
}

func TestLinuxAgentDetectsOverride(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\necho sovrel\n"), 0700); err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(dir, "systemctl")
	if err := checkLinuxAgentAccountWithCommand(t.Context(), "root", command); err == nil || !strings.Contains(err.Error(), "override") {
		t.Fatalf("missed systemd override: %v", err)
	}
	if err := checkLinuxAgentAccountWithCommand(t.Context(), "sovrel", command); err != nil {
		t.Fatal(err)
	}
}

func TestLinuxSystemAgentRejectsLegacyWritableState(t *testing.T) {
	if err := checkRootControlledPath("/etc", true); err != nil {
		t.Fatalf("trusted system directory rejected: %v", err)
	}
	missing := filepath.Join("/tmp", "sovrel-root-cache-missing-748d034d")
	if _, err := os.Lstat(missing); os.IsNotExist(err) {
		if err := checkRootControlledPath(missing, true); err == nil {
			t.Fatal("accepted a missing root cache under public /tmp")
		}
	}
	state := t.TempDir()
	if err := checkRootControlledPath(state, true); os.Geteuid() == 0 && err != nil {
		t.Fatalf("root-owned private state rejected: %v", err)
	} else if os.Geteuid() != 0 && err == nil {
		t.Fatal("accepted state owned by a non-root account")
	}
	if os.Geteuid() != 0 {
		return
	}
	if err := os.Chmod(state, 0770); err != nil {
		t.Fatal(err)
	}
	if err := checkRootControlledPath(state, true); err == nil {
		t.Fatal("accepted group-writable system agent state")
	}
	if err := os.Chmod(state, os.ModeSticky|0777); err != nil {
		t.Fatal(err)
	}
	if err := checkRootControlledPath(state, true); err == nil {
		t.Fatal("accepted writable sticky system agent state")
	}
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(state, "cache")
	if err := os.Symlink("/etc", link); err != nil {
		t.Fatal(err)
	}
	if err := checkRootControlledPath(link, true); err == nil {
		t.Fatal("accepted symlink in system agent state")
	}
}
