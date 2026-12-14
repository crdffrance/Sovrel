package app

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/privatefile"
)

func TestProtectionAgeLimit(t *testing.T) {
	for _, test := range []struct {
		backup, configured string
		want               time.Duration
	}{
		{"daily", "", 48 * time.Hour},
		{"6h", "auto", 12 * time.Hour},
		{"off", "auto", 0},
		{"off", "7d", 7 * 24 * time.Hour},
		{"6h", "off", 0},
	} {
		if got := ProtectionAgeLimit(test.backup, test.configured); got != test.want {
			t.Errorf("%q, %q: got %s, want %s", test.backup, test.configured, got, test.want)
		}
	}
}

func TestProtectionAgeScheduleIsSaved(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "config.yaml")
	if err := os.WriteFile(file, []byte("host: test\ncache_dir: "+filepath.Join(root, "cache")+"\nbackup_interval: 6h\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(file, 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runDaemonSchedule(file, []string{"--protection-max-age", "7d"}, &output, &output); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(file)
	if err != nil || c.ProtectionMaxAge != "7d" {
		t.Fatalf("schedule: %q, %v", c.ProtectionMaxAge, err)
	}
}
