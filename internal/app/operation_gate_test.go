package app

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/filelock"
)

func TestDesktopOperationsDeferSystemUpdate(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "SYSTEM", "config.yaml")
	plan := filepath.Join(plansRoot(base), "other", "config.yaml")
	if !usesProfileGate(base, base) || !usesProfileGate(base, plan) || usesProfileGate(base, filepath.Join(dir, "other", "config.yaml")) {
		t.Fatal("incorrect profile match")
	}
	if runtime.GOOS == "windows" {
		if !usesProfileGate(base, strings.ToLower(base)) || !usesProfileGate(base, strings.ToLower(plan)) {
			t.Fatal("different capitalization bypassed program data lock")
		}
		return
	}
	personal := filepath.Join(dir, "personal", "config.yaml")
	cli := filepath.Join(dir, "sovrel")
	if err = os.WriteFile(cli, []byte("test CLI"), 0555); err != nil {
		t.Fatal(err)
	}
	// macOS desktop and Linux personal CLI do not share the system profile.
	for _, profile := range []string{personal, ""} {
		op, err := lockOperation(profile, cli, false)
		if err != nil {
			t.Fatal(err)
		}
		other, err := lockOperation(profile, cli, false)
		if err != nil {
			t.Fatal(err)
		}
		op.Close()
		if update, err := lockOperation(base, cli, true); update != nil || !errors.Is(err, filelock.ErrBusy) {
			t.Fatal("updater ignored a desktop operation", err)
		}
		other.Close()
		update, err := lockOperation(base, cli, true)
		if err != nil {
			t.Fatal("lock leaked", err)
		}
		if start, err := lockOperation(profile, cli, false); start != nil || !errors.Is(err, filelock.ErrBusy) {
			t.Fatal("desktop operation raced update", err)
		}
		update.Close()
	}
	link := cli + ".link"
	if err = os.Symlink(cli, link); err != nil {
		t.Fatal(err)
	}
	if guard, err := lockOperation(base, link, true); guard != nil || err == nil {
		t.Fatal("followed symlink")
	}
}
