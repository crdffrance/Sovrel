package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Run twice on a disposable OverlayFS mount with xino=off. Between runs
// evict dentries externally and pass the logged IDs in SOVREL_TEST_PINS.
// The test itself never modifies the mount or kernel cache settings.
func TestConsoleOverlayPins(t *testing.T) {
	dir := os.Getenv("SOVREL_TEST_OVERLAY_ROOT")
	if dir == "" {
		t.Skip("requires OverlayFS fixture containing tree/")
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	c := Config{}
	root, err := allowTree(file, c, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(root.ID, ":overlay:") {
		t.Fatal("missing overlay file ID")
	}
	const key = "data/tree"
	var pinned map[string]string
	if prior := os.Getenv("SOVREL_TEST_PINS"); prior != "" {
		a, b, ok := strings.Cut(prior, ",")
		if !ok {
			t.Fatal("expected anchor,child")
		}
		root.ID = a
		pinned = map[string]string{key: b}
	}
	m := managedPlan{Roots: map[string]allowedTree{"data": root}}
	jobs, ids, err := m.sources(file, c, []string{key}, pinned)
	if err != nil || len(jobs) != 1 || !strings.Contains(ids[key], ":overlay:") {
		t.Fatalf("invalid source %v %v", ids, err)
	}
	child := filepath.Join(dir, "tree")
	check := jobs[0].Roots[0].CheckSource
	info, err := os.Lstat(child)
	if err != nil || !check(child, info) {
		t.Fatal("scan refused approved directory")
	}
	if name := os.Getenv("SOVREL_TEST_ENTRY"); name != "" {
		path := filepath.Join(child, name)
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if check(path, info) != (os.Getenv("SOVREL_TEST_REJECT") == "") {
			t.Fatal("unexpected file boundary decision")
		}
	}
	t.Logf("pins=%s,%s", root.ID, ids[key])
	ids[key] += "invalid"
	if _, _, err = m.sources(file, c, []string{key}, ids); err == nil {
		t.Fatal("accepted a different child")
	}
}

func TestConsoleLegacyDirectoryGrant(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "source")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := treeIdentity(dir, info)
	if err != nil {
		t.Fatal(err)
	}
	id, err := directoryIdentity(dir, info, legacy)
	if err != nil || id != legacy {
		t.Fatalf("legacy grant changed: %q %v", id, err)
	}
	if err = os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}

	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}

	if _, err = directoryIdentity(dir, info, ""); err == nil {
		t.Fatal("accepted stale stat after replacement")
	}
}
