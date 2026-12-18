package maint

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Stop a separate process at a known durability boundary. A returned error
// would run deferred cleanup, which is exactly what these tests must avoid.
type crashStore struct{ store.Store }

const crashExit = 85

func (s crashStore) PutNew(ctx context.Context, key string, b []byte) error {
	if strings.HasPrefix(key, "commits/") {
		os.Exit(crashExit)
	}
	return s.Store.PutNew(ctx, key, b)
}
func (s crashStore) Delete(ctx context.Context, key string) error {
	err := s.Store.Delete(ctx, key)
	if err == nil && strings.HasPrefix(key, "commits/") {
		os.Exit(crashExit)
	}
	return err
}
func crashBackup(dir string) (model.Options, model.Job) {
	return model.Options{Host: "host", CacheDir: filepath.Join(dir, "cache"), Compression: "auto", Workers: 1}, model.Job{Name: "docs", Roots: []model.Root{{Name: "docs", Path: filepath.Join(dir, "source")}}}
}

func TestRepositoryProcessDeath(t *testing.T) {
	policy := map[string]int{"docs": 30}
	if op := os.Getenv("SOVREL_TEST_CRASH_PHASE"); op != "" {
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		v, err := vault.Load("binding", "key")
		if err != nil {
			t.Fatal(err)
		}
		s, err := store.OpenExisting(t.Context(), store.Config{LocalPath: filepath.Join(dir, "remote")})
		if err != nil {
			t.Fatal(err)
		}
		switch op {
		case "backup":
			opt, job := crashBackup(dir)
			_, _, err = engine.Backup(t.Context(), crashStore{s}, v, opt, job)
		case "prune":
			err = Prune(t.Context(), crashStore{s}, v, "host", policy, true, io.Discard, 1)
		}
		t.Fatalf("did not reach interruption boundary: %v", err)
	}
	for _, op := range []string{"backup", "prune"} {
		t.Run(op, func(t *testing.T) {
			r := setup(t)
			r.chunks(t, "old", "safe")
			expired := r.snapshot(t, "host", "docs", 60, []model.Entry{r.file("file.txt", "old")})
			keep := r.snapshot(t, "host", "docs", 1, []model.Entry{r.file("file.txt", "safe")})
			opt, job := crashBackup(r.dir)
			src := job.Roots[0].Path
			if err := os.Mkdir(src, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(src, "file.txt"), []byte("next"), 0600); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestRepositoryProcessDeath$")
			cmd.Dir = r.dir
			cmd.Env = append(os.Environ(), "SOVREL_TEST_CRASH_PHASE="+op)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != crashExit {
				t.Fatalf("child: %v %s", err, output)
			}
			check := func(id, name, want string) {
				t.Helper()
				dir := t.TempDir()
				if err := Restore(ctx, r.s, r.v, id, "", dir); err != nil {
					t.Fatal(err)
				}
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || sha256.Sum256(b) != sha256.Sum256([]byte(want)) {
					t.Fatalf("wrong data after %s interruption: %v", op, err)
				}
			}
			check(keep, "file.txt", "safe")
			if op == "backup" {
				ids, err := r.s.List(ctx, "commits/")
				if err != nil || len(ids) != 2 {
					t.Fatalf("incomplete point published: %v %v", ids, err)
				}
				check(expired, "file.txt", "old")
				snap, _, err := engine.Backup(ctx, r.s, r.v, opt, job)
				if err != nil {
					t.Fatal(err)
				}
				check(snap.ID, "docs/file.txt", "next")
			} else {
				if _, err := engine.ReadSnapshot(ctx, r.s, r.v, expired); !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("expired point still visible: %v", err)
				}
				if err := Prune(ctx, r.s, r.v, "host", policy, true, io.Discard, 1); err != nil {
					t.Fatal(err)
				}
				ids, err := r.s.List(ctx, "retiring/")
				if err != nil || len(ids) > 0 {
					t.Fatalf("cleanup incomplete: %v %v", ids, err)
				}
			}
			if err := Verify(ctx, r.s, r.v, t.TempDir(), 30, true); err != nil {
				t.Fatal(err)
			}
			check(keep, "file.txt", "safe")
		})
	}
}
