package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutomaticUpdatePolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-policy")
	if policy, err := readAutomaticPolicy(path); err != nil || policy != "" {
		t.Fatalf("missing policy: %q, %v", policy, err)
	}
	for _, policy := range []string{"stable", "preview", "off"} {
		if err := os.WriteFile(path, []byte(policy+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := readAutomaticPolicy(path); err != nil || got != policy {
			t.Fatalf("readAutomaticPolicy: %q, %v, want %q", got, err, policy)
		}
	}
	for _, invalid := range []string{"", "stable\npreview", "https://example.com", strings.Repeat("x", 17)} {
		if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readAutomaticPolicy(path); err == nil {
			t.Fatalf("accepted invalid policy %q", invalid)
		}
	}
}
