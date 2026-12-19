//go:build linux

package sqlbackup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRootSQLClientRejectsWritablePath(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "mariadb")
	if err := os.WriteFile(client, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	resolved, err := trustedSQLExecutable("mariadb")
	if err != nil || resolved != client {
		t.Fatalf("trusted SQL client was not selected: %q, %v", resolved, err)
	}
	if os.Geteuid() != 0 {
		return
	}
	if err := os.Chmod(client, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := trustedSQLExecutable("mariadb"); err == nil {
		t.Fatal("root accepted a writable SQL executable")
	}
	if err := os.Chmod(client, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := trustedSQLExecutable("mariadb"); err == nil {
		t.Fatal("root accepted a SQL executable in a writable directory")
	}
}

func TestDebianPostgresClientAliases(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root client checks")
	}
	t.Setenv("PATH", "/usr/bin")
	for _, name := range []string{"pg_dump", "psql"} {
		alias := filepath.Join("/usr/bin", name)
		if resolved, err := filepath.EvalSymlinks(alias); err != nil || resolved != "/usr/share/postgresql-common/pg_wrapper" {
			t.Skip("requires Debian postgresql-common")
		}
		got, err := trustedSQLExecutable(name)
		if err != nil || got != alias {
			t.Fatalf("wrapper dispatch for %s: %q, %v", name, got, err)
		}
	}
}
