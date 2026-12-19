package app

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
)

func TestDatabaseConfigAcceptsSocketAndOptionalDefaultsFile(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.yaml")
	base := fmt.Sprintf("host: sql-test\ncache_dir: %q\nbackups:\n  - name: application-db\n    database:\n      engine: mariadb\n      name: application\n", filepath.Join(dir, "cache"))
	defaults := filepath.Join(dir, "db.cnf")
	for _, tc := range []struct{ suffix, file string }{
		{"", ""},
		{fmt.Sprintf("      defaults_file: %q\n", defaults), defaults},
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
	if err := run("set", "--consistency", "best-effort", "threatcenter"); err != nil {
		t.Fatal(err)
	}
	check(model.SQLBestEffort, 0)
	if err := run("set", "--consistency", "transaction", "threatcenter"); err != nil {
		t.Fatal(err)
	}
	check(model.SQLTransaction, 0)
	// A refused change must leave a previously configured database usable.
	defaults := filepath.Join(dir, "client.cnf")
	withDefaults := fmt.Sprintf("host: sql-test\ncache_dir: %q\nbackups:\n  - name: threatcenter\n    database: {engine: mariadb, name: threatcenter, defaults_file: %q}\n", filepath.Join(dir, "cache"), defaults)
	if err := os.WriteFile(configPath, []byte(withDefaults), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("set", "--consistency", "best-effort", "threatcenter"); err == nil {
		t.Fatal("best-effort mode accepted a defaults file")
	}
	after, err := os.ReadFile(configPath)
	if err != nil || string(after) != withDefaults {
		t.Fatalf("the rejected SQL setting changed the configuration: %v", err)
	}
}

func TestDatabaseAddConsistencyDefaults(t *testing.T) {
	dir := t.TempDir()
	defaults := filepath.Join(dir, "client.cnf")
	if err := os.WriteFile(defaults, []byte("[client]\nuser=test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(defaults, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, engine, mode string
		args               []string
		socket             bool
	}{
		{"local-mariadb", "mariadb", model.SQLBestEffort, nil, true},
		{"local-mysql", "mysql", model.SQLBestEffort, nil, true},
		{"strict", "mariadb", model.SQLTransaction, []string{"--consistency", "transaction"}, true},
		{"explicit-lock", "mysql", model.SQLLocked, []string{"--consistency", "locked"}, true},
		{"credentials", "mariadb", model.SQLTransaction, []string{"--defaults-file", defaults}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, tc.name+".yaml")
			data := fmt.Sprintf("host: sql-test\ncache_dir: %q\nbackups:\n  - name: legacy\n    database: {engine: mariadb, name: legacy}\n", filepath.Join(dir, "cache"))
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if err := privatefile.Restrict(path, 0600); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"add", "--engine", tc.engine, "--database", "demo"}, tc.args...)
			var out, log bytes.Buffer
			err := runDatabase(path, append(args, "new-job"), &out, &log)
			if runtime.GOOS == "windows" && tc.socket {
				if err == nil || !strings.Contains(err.Error(), "--defaults-file") {
					t.Fatalf("expected Windows credential requirement, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := readConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Jobs) != 2 || cfg.Jobs[0].Database.Consistency != "" || cfg.Jobs[1].Database.Consistency != tc.mode {
				t.Fatal("wrong consistency stored or legacy job modified")
			}
			if !strings.Contains(out.String(), tc.mode) || strings.Contains(log.String(), "MyISAM") != (tc.mode == model.SQLBestEffort) {
				t.Fatalf("unexpected confirmation: %q %q", out.String(), log.String())
			}
		})
	}
}
