package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
			defer s.(interface{ Close() error }).Close()
			phrase := []byte("correct horse with a unique, long backup phrase")
			if err := writePrivateFixture(path("secret"), append(bytes.Clone(phrase), '\n'), 0600); err != nil {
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
			if _, err := RecoverWithPhrase(ctx, s, []byte("wrong long phrase that is certainly long enough")); !errors.Is(err, ErrRecoveryMismatch) || strings.Contains(err.Error(), "recovery kit") || !strings.Contains(err.Error(), "incorrect phrase") {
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
	defer s.(interface{ Close() error }).Close()
	phrase := []byte("one original phrase long enough for recovery")
	if err := writePrivateFixture(path("secret"), append(bytes.Clone(phrase), '\n'), 0600); err != nil {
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
	if available, err := PhraseRecoveryAvailable(ctx, s); err != nil || available {
		t.Fatalf("old repository method detection: %v, %v", available, err)
	}
	if _, err := RecoverWithPhrase(ctx, s, phrase); !errors.Is(err, ErrPhraseRecoveryUnavailable) {
		t.Fatalf("old repository without enrollment: %v", err)
	}
	if err := EnsurePhraseRecovery(ctx, s, path("vault"), path("secret")); err != nil {
		t.Fatal(err)
	}
	if available, err := PhraseRecoveryAvailable(ctx, s); err != nil || !available {
		t.Fatalf("enrolled repository method detection: %v, %v", available, err)
	}
	recovered, err := RecoverWithPhrase(ctx, s, phrase)
	if err != nil || recovered.Fingerprint() != v.Fingerprint() {
		t.Fatalf("enrolled repository: %v", err)
	}
	data, err := s.Get(ctx, phraseRecoveryKey)
	if err != nil {
		t.Fatal(err)
	}
	var phraseEnvelope phraseRecoveryEnvelope
	if err := json.Unmarshal(data, &phraseEnvelope); err != nil {
		t.Fatal(err)
	}
	phraseEnvelope.Encryption = EncryptionOff
	altered, err := json.Marshal(phraseEnvelope)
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
	if available, err := PhraseRecoveryAvailable(ctx, s); !errors.Is(err, ErrRecoveryMismatch) || available {
		t.Fatalf("altered recovery method detection: %v, %v", available, err)
	}
	if err := s.Delete(ctx, phraseRecoveryKey); err != nil {
		t.Fatal(err)
	}
	if err := s.PutNew(ctx, phraseRecoveryKey, data); err != nil {
		t.Fatal(err)
	}
	header, err := s.Get(ctx, recoveryKey)
	if err != nil {
		t.Fatal(err)
	}
	var original envelope
	if err := json.Unmarshal(header, &original); err != nil {
		t.Fatal(err)
	}
	original.Encryption = EncryptionOff
	modifiedHeader, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, recoveryKey); err != nil {
		t.Fatal(err)
	}
	if err := s.PutNew(ctx, recoveryKey, modifiedHeader); err != nil {
		t.Fatal(err)
	}
	if _, err := RecoverWithPhrase(ctx, s, phrase); !errors.Is(err, ErrRecoveryMismatch) {
		t.Fatalf("repository header substitution accepted: %v", err)
	}
}
