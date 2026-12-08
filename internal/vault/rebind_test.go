package vault

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRebindLocalRecoversLostSecretWithoutChangingRepository(t *testing.T) {
	dir, s, before, _ := rawVaultFixture(t)
	path := func(name string) string { return filepath.Join(dir, name) }
	old, err := before.Seal("test/old", []byte("old snapshot content"))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckPublicKey(path("vault"), path("public")); err != nil {
		t.Fatal(err)
	}
	if err := replacePrivate(path("secret"), []byte(conversionPhrase+"\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path("vault"), path("secret")); err == nil {
		t.Fatal("old raw binding unexpectedly accepted the replacement phrase")
	}
	if _, err := RebindLocal(t.Context(), s, path("vault"), path("secret"), path("private"), path("public"), "incorrect"); err == nil {
		t.Fatal("incorrect fingerprint accepted")
	}
	b, err := readBinding(path("vault"))
	if err != nil || b.Mode != "raw" {
		t.Fatal("failed recovery changed the existing binding")
	}
	after, err := RebindLocal(t.Context(), s, path("vault"), path("secret"), path("private"), path("public"), before.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	if after.Fingerprint() != before.Fingerprint() {
		t.Fatal("recovery changed repository identity")
	}
	contents, err := after.Open("test/old", old)
	if err != nil || string(contents) != "old snapshot content" {
		t.Fatalf("old ciphertext unreadable after recovery: %v", err)
	}
	if err := Validate(t.Context(), s, after); err != nil {
		t.Fatal(err)
	}
	if err := replacePrivate(path("secret"), []byte("Another long and unique recovery passphrase\n")); err != nil {
		t.Fatal(err)
	}
	rotated, err := RebindLocal(t.Context(), s, path("vault"), path("secret"), path("private"), path("public"), before.Fingerprint())
	if err != nil || rotated.Fingerprint() != before.Fingerprint() {
		t.Fatalf("recovery from a lost phrase failed: %v", err)
	}
	if err := os.WriteFile(path("wrong-public"), []byte("not a public key"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckPublicKey(path("vault"), path("wrong-public")); err == nil {
		t.Fatal("unrelated public key accepted")
	}
}
