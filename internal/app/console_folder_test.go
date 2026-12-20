package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/vault"
)

func folderFixture(t *testing.T, plan string) (string, managedPlan, connection) {
	t.Helper()
	_, base, _ := manualFixture(t)
	path, e := PlanConfigPath(base, plan)
	if e != nil {
		t.Fatal(e)
	}
	dir := filepath.Dir(path)
	if e = os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	secret := make([]byte, 32)
	if _, e = rand.Read(secret); e != nil {
		t.Fatal(e)
	}
	if e = writePrivateFixture(filepath.Join(dir, "secret"), secret, 0600); e != nil {
		t.Fatal(e)
	}
	if e = vault.Keygen(filepath.Join(dir, "private"), filepath.Join(dir, "public")); e != nil {
		t.Fatal(e)
	}
	text := fmt.Sprintf("host: qa\nrepository: {local_path: %q}\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "repo"), filepath.Join(dir, "vault"), filepath.Join(dir, "secret"), filepath.Join(dir, "public"), filepath.Join(dir, "cache"))
	if e = writePrivateFixture(path, []byte(text), 0600); e != nil {
		t.Fatal(e)
	}
	a, e := readConnection(base)
	if e != nil {
		t.Fatal(e)
	}
	a.Plans = []string{plan}
	if e = privateWrite(base+".connection", a); e != nil {
		t.Fatal(e)
	}
	if e = privateWrite(base+".controls", localControls{Agent: a.ID, Grant: "prior-local-grant"}); e != nil {
		t.Fatal(e)
	}
	c, e := readConfig(path)
	if e != nil {
		t.Fatal(e)
	}
	m := managedPlan{Base: base, Plan: plan, Agent: a.ID, Binding: binding(c), Active: localSettings(c), Status: "local", Revision: 9}
	if e = publishPolicy(path, m, true); e != nil {
		t.Fatal(e)
	}
	return path, m, a
}

func folderCommand(t *testing.T, path string, args ...string) string {
	t.Helper()
	var output bytes.Buffer
	if err := RunCLI(context.Background(), append([]string{"--config", path}, args...), &output, &output); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, output.String())
	}
	return output.String()
}

func folderState(t *testing.T, path string) (Config, managedPlan) {
	t.Helper()
	c, e := readConfig(path)
	if e != nil {
		t.Fatal(e)
	}
	m, e := managed(path, c)
	if e != nil {
		t.Fatal(e)
	}
	return c, m
}

func TestConsoleFolderCLI(t *testing.T) {
	path, m, a := folderFixture(t, "default")
	folderCommand(t, path, "init")
	home := filepath.Join(filepath.Dir(path), "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "été.txt")
	content := []byte("CLI folder backup\x00")
	if err := os.WriteFile(file, content, 0600); err != nil {
		t.Fatal(err)
	}
	old, _ := folderState(t, path)
	before := catalog(path, "default", old, a)
	grants := controls(path, a)
	folderCommand(t, path, "backup", "files", "--path", home)
	c, after := folderState(t, path)
	m.Binding = binding(c)
	if !reflect.DeepEqual(after, m) || controls(path, a) != grants {
		t.Fatal("policy or grants changed")
	}
	live := catalog(path, "default", c, a)
	if live.Binding == before.Binding || live.Grant != before.Grant || len(live.Jobs) != 1 {
		t.Fatal("live authorization not scoped to new sources")
	}
	status, e := collectStatus(path, path, c, after, a)
	if e != nil || status.LocalSources != 1 || len(status.SourceNames) != 0 || status.Live == nil || len(status.Events) == 0 {
		t.Fatalf("missing CLI event or metadata disclosure: %v %+v", e, status)
	}
	to := filepath.Join(filepath.Dir(path), "restored")
	folderCommand(t, path, "restore", "--path", file, "--to", to)
	got, e := os.ReadFile(filepath.Join(to, "home", "été.txt"))
	if e != nil || !bytes.Equal(got, content) {
		t.Fatal("restore mismatch", e)
	}
	ctx := context.WithValue(context.Background(), cliInvocation{}, true)
	ctx, obs := startCLIReport(ctx, path, path, c, "backup", c.Jobs, newRunLog(io.Discard))
	if obs == nil {
		t.Fatal("no observer")
	}
	defer obs.finish(nil)
	reportOperation(ctx, OperationProgress{Job: c.Jobs[0].Name, Phase: PhaseBackup, Done: 42, Total: 100, Stats: model.Stats{UploadedBytes: 23}})
	status, e = collectStatus(path, path, c, after, a)
	if e != nil || status.Task != "backup" || status.Done != 42 || status.Live.Origin != "cli" || status.Live.Current != live.Jobs[0].ID {
		t.Fatal("progress not delivered", e, status)
	}
}

func TestConsoleFolderSelection(t *testing.T) {
	path, m, a := folderFixture(t, "work")
	one, two, three := t.TempDir(), t.TempDir(), t.TempDir()
	folderCommand(t, path, "source", "add", one, "--job", "legacy")
	folderCommand(t, path, "source", "add", two, "--job", "legacy")
	folderCommand(t, path, "backup", "files", "--path", three, "--name", "media", "--configure", "--exclude", "*.tmp,*.tmp", "--include", "*.csv")
	c, after := folderState(t, path)
	if len(c.Jobs) != 2 || len(c.Jobs[0].Roots) != 2 || c.Jobs[1].Name != "media" || !slices.Equal(c.Jobs[1].Exclude, []string{"*.tmp"}) || !slices.Equal(c.Jobs[1].Include, []string{"*.csv"}) {
		t.Fatal(c.Jobs)
	}
	folderCommand(t, path, "source", "add", three)
	folderCommand(t, path, "backup", "files", "--path", t.TempDir(), "--path", t.TempDir(), "--configure")
	c, after = folderState(t, path)
	if len(c.Jobs) != 4 {
		t.Fatal("multi-path edit lost a job")
	}
	folderCommand(t, path, "backup", "files", "--path", t.TempDir(), "--dry-run")
	_, again := folderState(t, path)
	if !reflect.DeepEqual(again, after) {
		t.Fatal("no-op changed approval")
	}
	if e := publishPolicy(path, m, false); !errors.Is(e, errPolicy) {
		t.Fatal("stale policy write", e)
	}
	if controls(m.Base, a).Schedules {
		t.Fatal("disabled schedules re-enabled")
	}
}

func TestConsoleFolderRepair(t *testing.T) {
	for _, changed := range []string{"none", "schedule", "repository", "other-source", "renamed", "ownership", "monitor", "unpaired"} {
		t.Run(changed, func(t *testing.T) {
			path, m, a := folderFixture(t, "default")
			folderCommand(t, path, "source", "add", t.TempDir())
			_, m = folderState(t, path)
			dir := t.TempDir()
			if changed == "other-source" {
				if err := appendFileBackupYAML(path, t.TempDir(), "", nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			name := ""
			if changed == "renamed" {
				name = "different"
			}
			if err := appendFileBackupYAML(path, dir, name, nil, nil); err != nil {
				t.Fatal(err)
			}
			switch changed {
			case "schedule", "repository":
				b, e := os.ReadFile(path)
				if e != nil {
					t.Fatal(e)
				}
				if changed == "schedule" {
					b = append(b, []byte("backup_interval: 6h\n")...)
				} else {
					b = bytes.Replace(b, []byte("repo\""), []byte("repo-other\""), 1)
				}
				if e = os.WriteFile(path, b, 0600); e != nil {
					t.Fatal(e)
				}
			case "ownership", "monitor":
				if changed == "ownership" {
					a.ID = "other"
				} else {
					a.ObserveOnly = true
				}
				if e := privateWrite(path+".connection", a); e != nil {
					t.Fatal(e)
				}
			case "unpaired":
				if e := os.Remove(path + ".connection"); e != nil {
					t.Fatal(e)
				}
			}
			c, e := readConfig(path)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = managed(path, c); !errors.Is(e, errPolicy) {
				t.Fatal("unapproved edit accepted", e)
			}
			err := addSource(path, []string{dir}, io.Discard, io.Discard)
			if changed == "none" {
				if err != nil {
					t.Fatal(err)
				}
				_, updated := folderState(t, path)
				if m.Revision != updated.Revision {
					t.Fatal("lost revision")
				}
				return
			}
			var saved managedPlan
			if privateRead(path+".console", &saved) != nil || !reflect.DeepEqual(saved, m) {
				t.Fatal("unexpected authorization change")
			}
		})
	}
}

func TestConsoleFolderPreservesPolicy(t *testing.T) {
	path, m, _ := folderFixture(t, "default")
	m.Revision = 42
	m.Status = "pending"
	m.BackupPending = true
	m.Proposed.Backup = "6h"
	m.Received = time.Now().UTC()
	if err := privateWrite(path+".console", m); err != nil {
		t.Fatal(err)
	}
	folderCommand(t, path, "source", "add", t.TempDir())
	_, got := folderState(t, path)
	if got.Status != "rejected" || got.BackupPending || !reflect.DeepEqual(got.Active, m.Active) || got.Revision != 42 || len(got.History) != 1 {
		t.Fatal(got)
	}
}

func TestConsoleFolderConcurrent(t *testing.T) {
	path, _, _ := folderFixture(t, "default")
	dirs := []string{t.TempDir(), t.TempDir(), t.TempDir()}
	done := make(chan error, len(dirs))
	for _, dir := range dirs {
		go func() { done <- addSource(path, []string{dir}, io.Discard, io.Discard) }()
	}
	for range dirs {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	c, _ := folderState(t, path)
	if len(c.Jobs) != len(dirs) {
		t.Fatal("lost a concurrent edit")
	}
}

func TestConsoleFolderNoImplicitApproval(t *testing.T) {
	for _, scenario := range []string{"protected", "prior-edit", "delegated", "changed-during-edit"} {
		t.Run(scenario, func(t *testing.T) {
			path, m, _ := folderFixture(t, "default")
			dir := t.TempDir()
			switch scenario {
			case "protected":
				dir = filepath.Join(filepath.Dir(path), "cache")
				if e := os.MkdirAll(dir, 0700); e != nil {
					t.Fatal(e)
				}
			case "prior-edit":
				if err := appendFileBackupYAML(path, t.TempDir(), "", nil, nil); err != nil {
					t.Fatal(err)
				}
			case "delegated":
				m.Roots = map[string]allowedTree{"docs": {Path: dir, ID: "protected"}}
				if e := privateWrite(path+".console", m); e != nil {
					t.Fatal(e)
				}
			case "changed-during-edit":
				c, _ := folderState(t, path)
				if err := appendFileBackupYAML(path, dir, "other", nil, nil); err != nil {
					t.Fatal(err)
				}
				if e := keepFolderApproval(path, c, folderJob(c, dir, "", nil, nil), io.Discard); !errors.Is(e, errPolicy) {
					t.Fatal(e)
				}
			}
			if scenario != "changed-during-edit" {
				err := addSource(path, []string{dir}, io.Discard, io.Discard)
				if scenario != "protected" && err != nil {
					t.Fatal(err)
				}
			}
			var saved managedPlan
			if privateRead(path+".console", &saved) != nil || !reflect.DeepEqual(saved, m) {
				t.Fatal("policy unexpectedly changed")
			}
		})
	}
}
