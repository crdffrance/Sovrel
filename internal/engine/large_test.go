package engine_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	mathrand "math/rand"
	"os"
	"path/filepath"
	"testing"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Set SOVREL_LARGE_TEST=1 to run the full 1 GiB insertion and restore
// acceptance test. Disk usage peaks around 4 GiB; RAM use is size-independent.
func TestOneGiBRecovery(t *testing.T) {
	if os.Getenv("SOVREL_LARGE_TEST") != "1" {
		t.Skip("set SOVREL_LARGE_TEST=1 for the 1 GiB acceptance test")
	}
	ctx := t.Context()
	dir := t.TempDir()
	s, err := store.New(ctx, store.Config{LocalPath: filepath.Join(dir, "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(io.Closer).Close()
	public := filepath.Join(dir, "public")
	private := filepath.Join(dir, "private")
	if err = vault.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret")
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	if err = os.WriteFile(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(secret, 0600); err != nil {
		t.Fatal(err)
	}
	v, err := vault.Init(ctx, s, filepath.Join(dir, "binding"), secret, public, false)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "source")
	if err = os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	opt := model.Options{Host: "test", CacheDir: filepath.Join(dir, "cache"), Compression: "auto"}
	job := model.Job{Name: "large", Roots: []model.Root{{Name: "share", Path: source}}}
	var generations []model.Snapshot
	var expected []string
	const size = 1 << 30
	for _, shift := range []bool{false, true} {
		f, err := os.Create(filepath.Join(source, "large.bin"))
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.New()
		w := io.MultiWriter(f, digest)
		if shift {
			if _, err = io.CopyN(w, mathrand.New(mathrand.NewSource(561)), 1<<20); err != nil {
				t.Fatal(err)
			}
		}
		if _, err = io.CopyN(w, mathrand.New(mathrand.NewSource(42)), size); err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
		sn, stats, err := engine.Backup(ctx, s, v, opt, job)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("shift=%t logical_read=%d uploaded_content=%d new_bytes=%d verified=%d", shift, stats.ReadBytes, stats.UploadedBytes, stats.NewBytes, stats.VerifiedBytes)
		if shift && (stats.UploadedBytes <= 0 || stats.UploadedBytes >= size/20) {
			t.Fatalf("increment exceeded 5%%: %+v", stats)
		}
		generations = append(generations, sn)
		expected = append(expected, fmt.Sprintf("%x", digest.Sum(nil)))
	}
	recovered, err := vault.Recover(context.Background(), s, private, v.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	for i, snap := range generations {
		dest := filepath.Join(dir, fmt.Sprintf("restore-%d", i))
		if err = maint.Restore(ctx, s, recovered, snap.ID, "share/large.bin", dest); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(filepath.Join(dest, "share", "large.bin"))
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.New()
		_, err = io.Copy(digest, f)
		ce := f.Close()
		if err != nil || ce != nil {
			t.Fatal(err, ce)
		}
		got := fmt.Sprintf("%x", digest.Sum(nil))
		if got != expected[i] {
			t.Fatalf("restore %d mismatch", i)
		}
		t.Logf("generation=%d restored_sha256=%s", i, got)
	}
}
