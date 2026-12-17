//go:build linux

package app

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestLinuxMigrationCommand(t *testing.T) {
	for _, args := range [][]string{{"--yes"}, {"--apply", "--dry-run"}, {"--user", "root"}} {
		if err := runDaemonCommand(t.Context(), systemPlan, append([]string{"migrate"}, args...), io.Discard, io.Discard); err == nil {
			t.Fatal(args)
		}
	}
	if err := runDaemonCommand(t.Context(), filepath.Join(t.TempDir(), "config.yaml"), []string{"migrate", "--apply"}, io.Discard, io.Discard); err == nil {
		t.Fatal("migrated a custom plan")
	}
	old, _ := linuxAgentUnit("sovrel")
	for _, u := range [][]byte{old, daemonUnit, bytes.Replace(old, []byte("NoNewPrivileges"), []byte("StateDirectory=sovrel\nStateDirectoryMode=0700\nNoNewPrivileges"), 1)} {
		if !migrationUnitOK(u) {
			t.Fatal("stock unit was rejected")
		}
	}
	if migrationUnitOK(append(bytes.Clone(old), []byte("ExecStartPost=/custom\n")...)) {
		t.Fatal("accepted a custom unit")
	}
}

func TestLinuxMigrationRejectsUnsafeState(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "fifo", "writable"} {
		t.Run(kind, func(t *testing.T) {
			parent := t.TempDir()
			external := filepath.Join(parent, "outside")
			if err := os.WriteFile(external, []byte("unchanged"), 0600); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(parent, "state")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(root, "entry")
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(external, p)
			case "hardlink":
				err = os.Link(external, p)
			case "fifo":
				err = syscall.Mkfifo(p, 0600)
			case "writable":
				err = os.Chmod(root, 0777)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := migrationInventory(root, os.Geteuid()); err == nil {
				t.Fatal("accepted unsafe state")
			}
			if data, err := os.ReadFile(external); err != nil || string(data) != "unchanged" {
				t.Fatal("changed outside file")
			}
		})
	}
}

func TestLinuxMigrationRollback(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires disposable root-owned test directory")
	}
	const legacy = 65534
	dir := t.TempDir()
	file := filepath.Join(dir, "vault.json")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0640); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, dir} {
		if err := os.Chown(p, legacy, legacy); err != nil {
			t.Fatal(err)
		}
	}
	changes, err := migrationInventory(dir, legacy)
	if err != nil || len(changes) != 2 {
		t.Fatalf("inventory: %v, %d", err, len(changes))
	}
	if _, err := migrationInventory(dir, legacy-1); err == nil {
		t.Fatal("accepted unexpected owner")
	}
	fail := errors.New("simulated vault error")
	if err := migratePermissions(changes, func() error {
		if err := checkRootControlledPath(file, false); err != nil {
			t.Error(err)
		}
		return fail
	}); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	for _, m := range changes {
		info, err := os.Lstat(m.path)
		if err != nil || info.Mode() != m.info.Mode() || int(info.Sys().(*syscall.Stat_t).Uid) != legacy || int(info.Sys().(*syscall.Stat_t).Gid) != legacy {
			t.Fatalf("rollback: %s %v", m.path, err)
		}
	}
	if err := migratePermissions(changes, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if again, err := migrationInventory(dir, legacy); err != nil || len(again) != 0 {
		t.Fatalf("second pass: %v, %d", err, len(again))
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "fixture" {
		t.Fatal("changed vault")
	}
	if err := os.Rename(file, file+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := changes[1].change(true); err == nil {
		t.Fatal("accepted replacement during rollback")
	}
}
