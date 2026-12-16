package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/privatefile"
)

// Run against an already-running supervisor on a disposable installed or
// isolated profile. No foreground backup command is used in this test.
func TestInstalledAgentBackupRestore(t *testing.T) {
	runInstalledAgentBackupRestore(t, "")
}

func runInstalledAgentBackupRestore(t *testing.T, destination string) {
	t.Helper()
	base := os.Getenv("SOVREL_AGENT_TEST_CONFIG")
	binary := os.Getenv("SOVREL_AGENT_TEST_CLI")
	if base == "" && binary == "" {
		t.Skip("requires a running native agent and a disposable profile")
	}
	if !filepath.IsAbs(base) || !filepath.IsAbs(binary) {
		t.Fatal("SOVREL_AGENT_TEST_CONFIG and SOVREL_AGENT_TEST_CLI must be absolute")
	}
	if err := os.MkdirAll(plansRoot(base), 0700); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(plansRoot(base), 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(plansRoot(base), "agent-test-")
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config.yaml")
	cache := filepath.Join(dir, "cache")
	t.Cleanup(func() {
		_ = os.Remove(config)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			active, err := daemonRunning(cache)
			if err == nil && !active {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove test fixture: %v", err)
		}
	})

	if err := privatefile.Restrict(dir, 0700); err != nil {
		t.Fatal(err)
	}

	source, repository, secret := filepath.Join(dir, "source"), filepath.Join(dir, "repository"), filepath.Join(dir, "secret")
	if destination != "" {
		repository = filepath.Join(destination, "repository")
	}
	public, private := filepath.Join(dir, "public.json"), filepath.Join(dir, "private.json")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	const filename = "notes été #1.txt"
	first, second := bytes.Repeat([]byte{0x00, 0x41, 0xff}, 32768), bytes.Repeat([]byte{0x00, 0x42, 0xfe}, 32768)
	file := filepath.Join(source, filename)
	if err := os.WriteFile(file, first, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("Disposable automatic backup test phrase"), 0600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, append([]string{"--config", config}, args...)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("installed CLI %q: %v\n%s\n%s", args, err, out, stderr.String())
		}
		return string(out)
	}
	run("keygen", "--private", private, "--public", public)
	settings := map[string]any{
		"host": "installed-agent-test", "repository": map[string]string{"local_path": repository},
		"local_vault": filepath.Join(dir, "vault.json"), "cache_dir": cache,
		"secret_file": secret, "secret_mode": "phrase", "recovery_public_key": public,
		"encryption": "xchacha20-poly1305", "backup_interval": "off",
		"verify_interval": "off", "prune_interval": "off",
		"backups": []map[string]string{{"name": "source", "path": source}},
	}
	data, err := yaml.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{secret, config} {
		if err := privatefile.Restrict(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	initOutput := run("init")
	_, fingerprint, _ := strings.Cut(initOutput, "repository fingerprint: ")
	fingerprint = strings.TrimSpace(strings.SplitN(fingerprint, "\n", 2)[0])
	if len(fingerprint) != 64 {
		t.Fatal("initialization did not return a recovery fingerprint")
	}

	wait := func(timeout time.Duration, condition func(DesktopPlanState) bool) DesktopPlanState {
		t.Helper()
		deadline := time.Now().Add(timeout)
		var status DesktopPlanState
		var err error
		for time.Now().Before(deadline) {
			status, err = ReadDesktopPlan(config)
			if err == nil && condition(status) {
				return status
			}
			time.Sleep(250 * time.Millisecond)
		}
		t.Fatalf("agent did not reach expected state: running=%t task=%q next=%v last=%v backup error=%q agent error=%q read error=%v",
			status.AgentRunning, status.ActiveTask, status.NextBackup, status.LastScheduledSuccess, status.BackupError, status.AgentError, err)
		return status
	}
	wait(25*time.Second, func(status DesktopPlanState) bool { return status.AgentRunning })
	if expected := os.Getenv("SOVREL_AGENT_TEST_ACCOUNT"); expected != "" {
		if status := run("agent", "status"); !strings.Contains(status, "agent_account="+expected+"\n") {
			t.Fatalf("expected agent account %q, got %s", expected, status)
		}
	}
	if out := run("snapshots"); strings.TrimSpace(out) != "" {
		t.Fatalf("disabled schedule created a restore point: %s", out)
	}
	run("agent", "schedule", "--backup", "1m")
	initial := wait(25*time.Second, func(status DesktopPlanState) bool {
		return status.AgentRunning && !status.LastScheduledSuccess.IsZero() && status.ActiveTask == ""
	})
	t.Log("Installed agent committed the first scheduled snapshot.")
	if err := os.WriteFile(file, second, 0600); err != nil {
		t.Fatal(err)
	}
	wait(85*time.Second, func(status DesktopPlanState) bool {
		return status.AgentRunning && status.LastScheduledSuccess.After(initial.LastScheduledSuccess) && status.ActiveTask == ""
	})
	run("agent", "schedule", "--backup", "off")
	run("verify", "--full")
	lines := strings.Split(strings.TrimSpace(run("snapshots")), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected two scheduled snapshots: %v", lines)
	}
	for i, want := range [][]byte{second, first} {
		id, _, _ := strings.Cut(lines[i], "\t")
		if len(id) != 64 {
			t.Fatalf("invalid restore point: %s", lines[i])
		}
		destination := filepath.Join(dir, fmt.Sprintf("restored-%d", i))
		args := []string{"restore", id, "--to", destination}
		if i == 1 {
			args = append([]string{"--identity", private, "--fingerprint", fingerprint}, args...)
		}
		run(args...)
		got, err := os.ReadFile(filepath.Join(destination, "source", filename))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restore %d differs from its source: %d bytes, %v", i, len(got), err)
		}
	}
	t.Log("Verified both scheduled snapshots and restored both versions byte-for-byte, including offline recovery of the older one.")
}
