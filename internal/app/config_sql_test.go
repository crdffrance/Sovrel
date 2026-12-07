package app

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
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
