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

func TestAgentIdentityOverride(t *testing.T) {
	dir := t.TempDir()
	generic := filepath.Join(dir, "defaults.conf")
	custom := filepath.Join(dir, "custom.conf")
	if err := os.WriteFile(generic, []byte("[Service]\n# User=ignored\nPrivateTmp=no\nRestartSec=10\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if agentIdentityOverride(nil) || agentIdentityOverride([]byte(generic+"\n")) {
		t.Fatal("unrelated defaults blocked migration")
	}
	paths := []byte(generic + " " + custom + "\n")
	if !agentIdentityOverride(paths) {
		t.Fatal("unreadable override ignored")
	}
	for _, line := range []string{"User=sovrel", " Group = sovrel", "DynamicUser=yes", "User="} {
		if err := os.WriteFile(custom, []byte("[Service]\n"+line+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if !agentIdentityOverride(paths) {
			t.Errorf("ignored %q", line)
		}
	}
}

func TestPlanDirectoryAccessAsServiceUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to switch user")
	}
	if _, err := os.Stat(linuxRunuserPath); err != nil {
		t.Skip("runuser unavailable")
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	if err := checkPlanDirectoryAccess(t.Context(), config, "nobody"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(plansRoot(config), 0700); err != nil {
		t.Fatal(err)
	}
	if err := checkPlanDirectoryAccess(t.Context(), config, "nobody"); err == nil {
		t.Fatal("accepted unreadable plan directory")
	}
	if err := checkPlanDirectoryAccess(t.Context(), config, "root"); err != nil {
		t.Fatal(err)
	}
}
