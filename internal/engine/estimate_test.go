package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestEstimateUsesBackupSelectionRules(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		"keep/a":        "one",
		"keep/secret":   "private",
		"excluded/omit": "ignored",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	job := model.Job{Name: "test", Roots: []model.Root{{Name: "files", Path: dir, Exclude: []string{"excluded"}}}}
	opt := model.Options{CacheDir: filepath.Join(dir, "cache"), ExcludePaths: []string{filepath.Join(dir, "keep", "secret")}}
	job.Roots = append(job.Roots, model.Root{Name: "gone", Path: filepath.Join(dir, "missing")})
	files, bytes, omitted, err := EstimateSelection(t.Context(), opt, job)
	if omitted != 1 {
		t.Fatal("unexpected unavailable count", omitted)
	}
	files, bytes, err = Estimate(context.Background(), opt, job)
	if err != nil || files != 1 || bytes != 3 {
		t.Fatalf("estimate: files=%d bytes=%d error=%v", files, bytes, err)
	}
}
