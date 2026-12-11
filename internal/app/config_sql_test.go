package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
)

func TestDatabaseConfigAcceptsSocketAndOptionalDefaultsFile(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.yaml")
	base := fmt.Sprintf("host: sql-test\ncache_dir: %q\nbackups:\n  - name: application-db\n    database:\n      engine: mariadb\n      name: application\n", filepath.Join(dir, "cache"))
	for _, tc := range []struct{ suffix, file string }{
		{"", ""},
		{"      defaults_file: /etc/sovrel/db.cnf\n", "/etc/sovrel/db.cnf"},
	} {
		if err := os.WriteFile(configFile, []byte(base+tc.suffix), 0600); err != nil {
			t.Fatal(err)
		}
		config, err := readConfig(configFile)
		if err != nil {
			t.Fatal(err)
		}
		if len(config.Jobs) != 1 || config.Jobs[0].Database == nil || config.Jobs[0].Database.DefaultsFile != tc.file {
			t.Fatalf("unexpected SQL configuration: %+v", config.Jobs)
		}
	}
	if err := os.WriteFile(configFile, []byte(base+"      defaults_file: db.cnf\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(configFile); err == nil {
		t.Fatal("relative defaults_file was accepted")
	}
}

func TestDatabaseSetLockedConsistencyKeepsOtherSettings(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	data := fmt.Sprintf("host: sql-test\ncache_dir: %q\nbackups:\n  - name: threatcenter\n    database: {engine: mariadb, name: threatcenter}\n", filepath.Join(dir, "cache"))
	if err := os.WriteFile(configPath, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(configPath, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) error { return runDatabase(configPath, args, io.Discard, io.Discard) }
	check := func(mode string, timeout time.Duration) {
		t.Helper()
		config, err := readConfig(configPath)
		if err != nil {
			t.Fatal(err)
		}
		db := config.Jobs[0].Database
		if db == nil || db.Engine != "mariadb" || db.Name != "threatcenter" || db.Consistency != mode || db.LockTimeout != timeout {
			t.Fatalf("unexpected database settings: %+v", db)
		}
	}
	if err := run("set", "--consistency", "locked", "--lock-timeout", "90s", "threatcenter"); err != nil {
		t.Fatal(err)
	}
	check(model.SQLLocked, 90*time.Second)
	if err := run("set", "--consistency", "locked", "threatcenter"); err != nil {
		t.Fatal(err)
	}
	check(model.SQLLocked, 90*time.Second)
	if err := run("set", "--consistency", "transaction", "--lock-timeout", "90s", "threatcenter"); err == nil {
		t.Fatal("transaction mode unexpectedly accepted a lock timeout")
	}
	check(model.SQLLocked, 90*time.Second)
	if err := run("set", "--consistency", "transaction", "threatcenter"); err != nil {
		t.Fatal(err)
	}
	check(model.SQLTransaction, 0)
}
