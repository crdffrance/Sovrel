package app

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

func TestRescueSelection(t *testing.T) {
	points := make([]model.Snapshot, 12)
	points[0] = model.Snapshot{Host: "host\n\x1b", Job: "Photos", ID: "1234567890abcdef", ChangeAlert: "unexpected changes", SkippedLockedFiles: 1}
	var output bytes.Buffer
	prompt := func(s string) setupPrompt {
		return setupPrompt{in: bufio.NewReader(strings.NewReader(s)), out: &output}
	}
	chosen, err := chooseRescuePoint(prompt("11\nn\np\nn\n12\n"), points)
	if err != nil || chosen != &points[11] {
		t.Fatalf("point=%v err=%v", chosen, err)
	}
	for _, label := range []string{"PARTIAL", "CHANGE ALERT", "Choose a number", "11–12", "1234567890ab"} {
		if !strings.Contains(output.String(), label) {
			t.Errorf("missing %q", label)
		}
	}
	if strings.Contains(output.String(), "\x1b") {
		t.Fatal("printed raw control character")
	}
	if chosen, err = chooseRescuePoint(prompt("q\n"), points); err != nil || chosen != nil {
		t.Fatal("did not cancel")
	}
	if _, err = chooseRescuePoint(prompt(""), points); !errors.Is(err, errInputExhausted) {
		t.Fatalf("missing selection: %v", err)
	}
	if _, err = chooseRescuePoint(prompt(""), nil); err == nil {
		t.Fatal("accepted empty repository")
	}
}

func TestRescueOffline(t *testing.T) {
	root := t.TempDir()
	path := func(name string) string { return filepath.Join(root, name) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"docs", "kit", "local"} {
		must(os.Mkdir(path(d), 0700))
	}
	secret := "  isolated rescue phrase with spaces  "
	config := path("local/config.yaml")
	repo := path("répertoire #1")
	target := path("recovered")
	kit := path("kit")
	must(vault.Keygen(path("kit/private.json"), path("local/public")))
	must(os.WriteFile(path("local/secret"), []byte(secret+"\n"), 0600))
	must(privatefile.Restrict(path("local/secret"), 0600))
	data := fmt.Sprintf("host: oldpc\nrepository: {local_path: %q}\nlocal_vault: %q\nsecret_file: %q\nsecret_mode: phrase\nrecovery_public_key: %q\ncache_dir: %q\nbackups:\n  - name: test\n    roots: [{name: docs, path: %q}]\n", repo, path("local/vault"), path("local/secret"), path("local/public"), path("local/cache"), path("docs"))
	must(os.WriteFile(config, []byte(data), 0600))
	must(privatefile.Restrict(config, 0600))
	var output bytes.Buffer
	run := func(args ...string) {
		t.Helper()
		must(Run(t.Context(), append([]string{"--config", config}, args...), &output, io.Discard))
	}
	run("init")
	fingerprint := strings.TrimPrefix(strings.SplitN(output.String(), "\n", 2)[0], "repository fingerprint: ")
	must(os.WriteFile(path("kit/fingerprint.txt"), []byte(fingerprint+"\n"), 0600))
	must(privatefile.Restrict(path("kit/fingerprint.txt"), 0600))
	for _, sample := range []string{"earlier", "updated data"} {
		must(os.WriteFile(path("docs/sample"), []byte(sample), 0600))
		run("backup", "--all")
	}
	must(os.Rename(path("local"), path("lost")))
	must(os.Rename(path("docs"), path("offline")))
	t.Setenv("SOVREL_CONFIG", config)
	invoke := func(answers string, args ...string) error {
		t.Helper()
		output.Reset()
		err := runRescue(t.Context(), args, strings.NewReader(answers), &output, newRunLog(&output))
		if strings.Contains(output.String(), secret) {
			t.Fatal("phrase printed")
		}
		return err
	}
	args := []string{"--from", repo, "--to", target}
	if err := invoke("phrase\nwrong "+secret+"\n", args...); err == nil || strings.Contains(output.String(), "oldpc") {
		t.Fatal("invalid phrase opened repository")
	}
	must(invoke("phrase\n"+secret+"\n2\n\n", args...))
	if !strings.Contains(output.String(), "cancelled") {
		t.Fatal("default confirmation must cancel")
	}
	if err := invoke("kit\n"+kit+"\n1\n", "--from", repo, "--to", filepath.Join(repo, "child")); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("inside repository: %v", err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatal("wrote before confirmation")
	}
	must(invoke(repo + "\n\n" + secret + "\n2\n" + target + "\ny\n"))
	check := func(folder, want string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(folder, "docs", "sample"))
		must(err)
		if string(b) != want {
			t.Fatalf("wrong version %q", b)
		}
	}
	check(target, "earlier")
	if err := invoke("kit\n"+kit+"\n1\ny\n", args...); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing target: %v", err)
	}
	check(target, "earlier")
	// A legacy copy without a phrase record must still work using the original kit.
	must(os.Rename(filepath.Join(repo, "repo", "phrase-recovery-v1"), path("envelope")))
	must(invoke(kit+"\n1\ny\n", "--from", repo, "--to", path("latest")))
	check(path("latest"), "updated data")
	// Selecting the parent folder is sufficient for a generated plan. If
	// multiple hosts are present the user must select one before unlocking.
	parent := path("external")
	subfolder := "sovrel/laptop/20261216-120000-012345abcdef"
	nested := filepath.Join(parent, subfolder)
	must(os.MkdirAll(filepath.Dir(nested), 0700))
	must(os.Rename(repo, nested))
	req := DesktopSetup{RepositoryType: "local", LocalPath: parent}
	prefixes, err := RecoveryPrefixes(t.Context(), req)
	must(err)
	if len(prefixes) != 1 || prefixes[0] != subfolder {
		t.Fatalf("single location: %v", prefixes)
	}
	other := filepath.Join(parent, "sovrel", "workstation", "repo")
	must(os.MkdirAll(other, 0700))
	header, err := os.ReadFile(filepath.Join(nested, "repo", "recovery-v1"))
	must(err)
	must(os.WriteFile(filepath.Join(other, "recovery-v1"), header, 0600))
	prefixes, err = RecoveryPrefixes(t.Context(), req)
	must(err)
	if len(prefixes) != 2 || prefixes[0] != subfolder || prefixes[1] != "sovrel/workstation" {
		t.Fatalf("multiple locations: %v", prefixes)
	}
	if err := invoke("\n", "--from", parent); err == nil || !strings.Contains(err.Error(), "folder number") {
		t.Fatal("ambiguous location silently selected")
	}
	must(invoke("1\n"+kit+"\n2\ny\n", "--from", parent, "--to", path("from-parent")))
	check(path("from-parent"), "earlier")
	if _, err := os.Stat(path("local")); !os.IsNotExist(err) {
		t.Fatal("created a profile")
	}
	if err := Run(t.Context(), []string{"--config", config, "rescue"}, io.Discard, io.Discard); err == nil {
		t.Fatal("accepted profile flag")
	}
}

func TestRecoveryPrefixesBounded(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sovrel")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	req := DesktopSetup{RepositoryType: "local", LocalPath: root}
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(other, "repo"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "repo", "recovery-v1"), []byte("not a backup"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(path, "other")); err == nil {
		if _, err := RecoveryPrefixes(t.Context(), req); !errors.Is(err, ErrDesktopRecoveryNotFound) {
			t.Fatalf("followed directory link: %v", err)
		}
	}
	for i := range 513 {
		if err := os.WriteFile(filepath.Join(path, fmt.Sprint(i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := RecoveryPrefixes(t.Context(), req); !errors.Is(err, ErrTooManyRecoveryFolders) {
		t.Fatalf("did not bound discovery: %v", err)
	}
	req.Prefix = "nonexistent"
	if _, err := RecoveryPrefixes(t.Context(), req); err == nil || errors.Is(err, ErrTooManyRecoveryFolders) {
		t.Fatalf("ignored explicit prefix: %v", err)
	}
}
