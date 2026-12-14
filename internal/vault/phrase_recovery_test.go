package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"sovrel.local/sovrel/internal/store"
)

func TestPhraseOnlyRecoveryAcrossEncryptionModes(t *testing.T) {
	for _, encryption := range []string{EncryptionAES, EncryptionXChaCha, EncryptionOff} {
		t.Run(encryption, func(t *testing.T) {
			ctx := t.Context()
			// No kit is available during recovery.
			root := t.TempDir()
			path := func(name string) string { return filepath.Join(root, name) }
			s, err := store.New(ctx, store.Config{LocalPath: path("repository")})
			if err != nil {
				t.Fatal(err)
			}
			phrase := []byte("correct horse with a unique, long backup phrase")
			if err := os.WriteFile(path("secret"), append(bytes.Clone(phrase), '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			if err := Keygen(path("private"), path("public")); err != nil {
				t.Fatal(err)
			}
			v, err := InitWithCipher(ctx, s, path("vault"), path("secret"), path("public"), true, encryption)
			if err != nil {
				t.Fatal(err)
			}
			content, err := v.Seal("test/file", []byte("restorable content"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path("vault")); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path("private")); err != nil {
				t.Fatal(err)
			}
			recovered, err := RecoverWithPhrase(ctx, s, phrase)
			if err != nil || recovered.Fingerprint() != v.Fingerprint() || recovered.Encryption() != encryption {
				t.Fatalf("phrase recovery: %v", err)
			}
			plain, err := recovered.Open("test/file", content)
			if err != nil || string(plain) != "restorable content" {
				t.Fatalf("restored content %q: %v", plain, err)
			}
			if _, err := RecoverWithPhrase(ctx, s, []byte("wrong long phrase that is certainly long enough")); !errors.Is(err, ErrRecoveryMismatch) {
				t.Fatalf("wrong phrase: %v", err)
			}
		})
	}
}

func TestPhraseRecoveryEnrollmentAndModeTamper(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	path := func(name string) string { return filepath.Join(root, name) }
	s, err := store.New(ctx, store.Config{LocalPath: path("repository")})
	if err != nil {
		t.Fatal(err)
	}
	phrase := []byte("one original phrase long enough for recovery")
	if err := os.WriteFile(path("secret"), append(bytes.Clone(phrase), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Keygen(path("private"), path("public")); err != nil {
		t.Fatal(err)
	}
	v, err := InitWithCipher(ctx, s, path("vault"), path("secret"), path("public"), true, EncryptionAES)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, phraseRecoveryKey); err != nil {
		t.Fatal(err)
	}
	if _, err := RecoverWithPhrase(ctx, s, phrase); !errors.Is(err, ErrPhraseRecoveryUnavailable) {
		t.Fatalf("old repository without enrollment: %v", err)
	}
	if err := EnsurePhraseRecovery(ctx, s, path("vault"), path("secret")); err != nil {
		t.Fatal(err)
	}
	recovered, err := RecoverWithPhrase(ctx, s, phrase)
	if err != nil || recovered.Fingerprint() != v.Fingerprint() {
		t.Fatalf("enrolled repository: %v", err)
	}
	data, err := s.Get(ctx, phraseRecoveryKey)
	if err != nil {
		t.Fatal(err)
	}
	var envelope phraseRecoveryEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	envelope.Encryption = EncryptionOff
	altered, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, phraseRecoveryKey); err != nil {
		t.Fatal(err)
	}
	if err := s.PutNew(ctx, phraseRecoveryKey, altered); err != nil {
		t.Fatal(err)
	}
	if _, err := RecoverWithPhrase(ctx, s, phrase); !errors.Is(err, ErrRecoveryMismatch) {
		t.Fatalf("cipher downgrade accepted: %v", err)
	}
}
