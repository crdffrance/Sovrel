package vault

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sovrel.local/sovrel/internal/privatefile"
	"testing"

	"sovrel.local/sovrel/internal/store"
)

const conversionPhrase = "A long, memorable secret for Sovrel backups"

func rawVaultFixture(t *testing.T) (string, store.Store, *Vault, []byte) {
	t.Helper()
	dir := t.TempDir()
	name := func(s string) string { return filepath.Join(dir, s) }
	s, err := store.New(t.Context(), store.Config{LocalPath: name("repository")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closer, ok := s.(interface{ Close() error }); ok {
			closer.Close()
		}
	})
	secret := make([]byte, 32)
	if _, err = rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	if err = writePrivateFixture(name("secret"), secret, 0400); err != nil {
		t.Fatal(err)
	}
	if err = Keygen(name("private"), name("public")); err != nil {
		t.Fatal(err)
	}
	v, err := Init(t.Context(), s, name("vault"), name("secret"), name("public"), false)
	if err != nil {
		t.Fatal(err)
	}
	return dir, s, v, secret
}

func TestConvertSecretPreservesExistingCiphertext(t *testing.T) {
	dir, s, before, _ := rawVaultFixture(t)
	name := func(s string) string { return filepath.Join(dir, s) }
	ciphertext, err := before.Seal("test/snapshot", []byte("old backup data"))
	if err != nil {
		t.Fatal(err)
	}
	headerBefore, err := s.Get(t.Context(), recoveryKey)
	if err != nil {
		t.Fatal(err)
	}
	after, err := ConvertSecret(name("vault"), name("secret"), []byte(conversionPhrase))
	if err != nil {
		t.Fatal(err)
	}
	if after.Fingerprint() != before.Fingerprint() {
		t.Fatal("repository fingerprint changed")
	}
	plaintext, err := after.Open("test/snapshot", ciphertext)
	if err != nil || string(plaintext) != "old backup data" {
		t.Fatalf("old ciphertext unreadable: %v", err)
	}
	if err = Validate(t.Context(), s, after); err != nil {
		t.Fatal(err)
	}
	headerAfter, err := s.Get(t.Context(), recoveryKey)
	if err != nil || !bytes.Equal(headerBefore, headerAfter) {
		t.Fatal("remote identity changed")
	}
	info, err := os.Stat(name("secret"))
	if err != nil || privatefile.Check(name("secret"), info) != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0400 {
		t.Fatalf("secret permissions changed: %v", err)
	}
	got, err := os.ReadFile(name("secret"))
	if err != nil || string(got) != conversionPhrase+"\n" {
		t.Fatal("secret was not replaced by the phrase")
	}
	b, err := readBinding(name("vault"))
	if err != nil || b.Mode != "passphrase" {
		t.Fatal("vault did not enter phrase mode")
	}
	if _, err = ConvertSecret(name("vault"), name("secret"), []byte(conversionPhrase)); err != nil {
		t.Fatalf("retry should be harmless: %v", err)
	}
	if err = replacePrivate(name("secret"), []byte("wrong phrase\n")); err != nil {
		t.Fatal(err)
	}
	if _, err = Load(name("vault"), name("secret")); err == nil {
		t.Fatal("wrong phrase unlocked vault")
	}
}

func TestConvertSecretResumesBothIntermediateStates(t *testing.T) {
	for _, state := range []string{"old binary", "new phrase"} {
		t.Run(state, func(t *testing.T) {
			dir, _, before, raw := rawVaultFixture(t)
			name := func(s string) string { return filepath.Join(dir, s) }
			b, err := readBinding(name("vault"))
			if err != nil {
				t.Fatal(err)
			}
			e, err := readEnvelope(b.RepoEnvelope)
			if err != nil {
				t.Fatal(err)
			}
			b.Salt = make([]byte, 16)
			if _, err = rand.Read(b.Salt); err != nil {
				t.Fatal(err)
			}
			k := localKEK([]byte(conversionPhrase), b.Salt)
			a, err := newAEAD(k)
			clear(k)
			if err != nil {
				t.Fatal(err)
			}
			b.Wrapped = a.Seal(nil, nil, raw, info(e.ID))
			encoded, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			if err = replacePrivate(name("vault"), encoded); err != nil {
				t.Fatal(err)
			}
			if state == "new phrase" {
				if err = replacePrivate(name("secret"), []byte(conversionPhrase+"\n")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = Load(name("vault"), name("secret")); err != nil {
				t.Fatalf("intermediate state unreadable: %v", err)
			}
			if state == "new phrase" {
				if _, err = ConvertSecret(name("vault"), name("secret"), []byte("A different, long passphrase for Sovrel")); err == nil {
					t.Fatal("wrong resume phrase accepted")
				}
			}
			after, err := ConvertSecret(name("vault"), name("secret"), []byte(conversionPhrase))
			if err != nil || after.Fingerprint() != before.Fingerprint() {
				t.Fatalf("conversion failed to resume: %v", err)
			}
		})
	}
}

func writePrivateFixture(path string, data []byte, mode os.FileMode) error {
	if err := os.WriteFile(path, data, 0600); err != nil {
		return err
	}
	return privatefile.Restrict(path, mode)
}
