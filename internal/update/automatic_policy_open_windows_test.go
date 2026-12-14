//go:build windows

package update

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsAutomaticPolicyRejectsLink(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy")
	if err := os.WriteFile(policy, []byte("stable\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := readAutomaticPolicy(policy); err != nil || got != "stable" {
		t.Fatalf("regular policy: %q, %v", got, err)
	}
	link := filepath.Join(dir, "linked-policy")
	if err := os.Symlink(policy, link); err != nil {
		t.Skipf("Windows symlink creation unavailable: %v", err)
	}
	if file, err := openAutomaticPolicy(link); err == nil {
		file.Close()
		t.Fatal("linked automatic update policy accepted")
	}
}
