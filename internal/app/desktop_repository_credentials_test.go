package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
)

func TestDesktopCredentialsNeverReturnStoredSecret(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := fmt.Sprintf("host: test\ncache_dir: %q\nrepository:\n  bucket: existing\n  region: eu-central-1\n  access_key_id: old-id\n  secret_access_key: old-secret\n", filepath.Join(filepath.Dir(path), "cache"))
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(path, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadDesktopDestinationCredentials(path)
	if err != nil || got.Kind != "s3" || got.Username != "old-id" || got.Password != "" {
		t.Fatalf("credential summary: %+v, %v", got, err)
	}
	if err := ReconnectDesktopDestination(context.Background(), path, DesktopDestinationCredentials{Kind: "s3", Username: "new-id"}); err == nil {
		t.Fatal("accepted an empty replacement secret")
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "old-secret") || strings.Contains(string(data), "new-id") {
		t.Fatalf("credentials changed after failed validation: %v", err)
	}
}
