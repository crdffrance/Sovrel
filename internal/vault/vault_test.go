package vault

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/store"
)

func TestRecoveryAndIntegrity(t *testing.T) {
	for _, mode := range []string{"raw", "passphrase"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			path := func(s string) string { return filepath.Join(dir, s) }
			s, err := store.New(ctx, store.Config{LocalPath: path("repository")})
			if err != nil {
				t.Fatal(err)
			}
			key := make([]byte, 32)
			rand.Read(key)
			if mode == "passphrase" {
				key = []byte("local unlock only\n")
			}
			if err = os.WriteFile(path("secret"), key, 0600); err != nil {
				t.Fatal(err)
			}
			if err = Keygen(path("private"), path("public")); err != nil {
				t.Fatal(err)
			}
			if err = Keygen(path("private"), path("public")); !errors.Is(err, os.ErrExist) {
				t.Fatalf("keygen overwrite: %v", err)
			}
			v, err := Init(ctx, s, path("local"), path("secret"), path("public"), mode == "passphrase")
			if err != nil {
				t.Fatal(err)
			}
			v2, err := Init(ctx, s, path("local"), path("secret"), path("public"), mode == "passphrase")
			if err != nil || v2.Fingerprint() != v.Fingerprint() {
				t.Fatalf("retry init: %v", err)
			}
			if err = Validate(ctx, s, v); err != nil {
				t.Fatal(err)
			}
			ct, err := v.Seal("pack/123", []byte("example content"))
			if err != nil {
				t.Fatal(err)
			}
			next, err := v.Seal("pack/123", []byte("example content"))
			if err != nil || bytes.Equal(ct, next) {
				t.Fatal("ciphertext reused")
			}
			header, err := s.Get(ctx, recoveryKey)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(header, key) {
				t.Fatal("clear key in uploaded envelope")
			}
			for _, name := range []string{"local", "secret", "public"} {
				if err = os.Remove(path(name)); err != nil {
					t.Fatal(err)
				}
			}
			recovered, err := Recover(ctx, s, path("private"), v.Fingerprint())
			if err != nil {
				t.Fatal(err)
			}
			got, err := recovered.Open("pack/123", ct)
			if err != nil || string(got) != "example content" {
				t.Fatalf("restore: %q, %v", got, err)
			}
			if _, err = recovered.Open("pack/other", ct); err == nil {
				t.Fatal("wrong context accepted")
			}
			ct[len(ct)-1] ^= 1
			if _, err = recovered.Open("pack/123", ct); err == nil {
				t.Fatal("corrupt ciphertext accepted")
			}
			if _, err = Recover(ctx, s, path("private"), strings.Repeat("0", 64)); err == nil {
				t.Fatal("incorrect offline fingerprint accepted")
			}
			var h envelope
			if err = json.Unmarshal(header, &h); err != nil {
				t.Fatal(err)
			}
			h.Suite = "MLKEM768-X25519"
			header, err = json.Marshal(h)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.Delete(ctx, recoveryKey); err != nil {
				t.Fatal(err)
			}
			if err = s.PutNew(ctx, recoveryKey, header); err != nil {
				t.Fatal(err)
			}
			if err = Validate(ctx, s, v); err == nil {
				t.Fatal("changed remote identity accepted")
			}
			if _, err = Recover(ctx, s, path("private"), v.Fingerprint()); err == nil {
				t.Fatal("unapproved suite accepted")
			}
		})
	}
}

func TestUnencryptedRepositoryKeepsIntegrityAndRecovery(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	s, err := store.New(ctx, store.Config{LocalPath: path("repository")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(interface{ Close() error }).Close()
	phrase := []byte("A long unique phrase for an unencrypted repository\n")
	if err := os.WriteFile(path("secret"), phrase, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Keygen(path("private"), path("public")); err != nil {
		t.Fatal(err)
	}
	v, err := InitWithEncryption(ctx, s, path("vault"), path("secret"), path("public"), true, false)
	if err != nil || v.Encryption() != "off" {
		t.Fatalf("unencrypted init: %v", err)
	}
	plain := []byte("content visible without decryption")
	object, err := v.Seal("test/object", plain)
	if err != nil || !bytes.Contains(object, plain) {
		t.Fatal("unencrypted object did not contain clear content")
	}
	if got, err := v.Open("test/object", object); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("unencrypted object unreadable: %v", err)
	}
	if _, err := v.Open("test/other", object); err == nil {
		t.Fatal("wrong object domain accepted")
	}
	altered := append([]byte(nil), object...)
	altered[len(altered)-1] ^= 1
	if _, err := v.Open("test/object", altered); err == nil {
		t.Fatal("tampered plaintext accepted")
	}
	if _, err := InitWithEncryption(ctx, s, path("vault"), path("secret"), path("public"), true, true); err == nil {
		t.Fatal("initialized repository accepted an encryption mode change")
	}
	loaded, err := Load(path("vault"), path("secret"))
	if err != nil || loaded.Encryption() != "off" {
		t.Fatalf("local reload: %v", err)
	}
	recovered, err := Recover(ctx, s, path("private"), v.Fingerprint())
	if err != nil || recovered.Encryption() != "off" {
		t.Fatalf("offline recovery: %v", err)
	}
	if got, err := recovered.Open("test/object", object); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("offline recovered object: %v", err)
	}
	if err := replacePrivate(path("secret"), []byte("Another long phrase for recovering clear backups\n")); err != nil {
		t.Fatal(err)
	}
	rebound, err := RebindLocal(ctx, s, path("vault"), path("secret"), path("private"), path("public"), v.Fingerprint())
	if err != nil || rebound.Encryption() != "off" {
		t.Fatalf("local recovery changed encryption mode: %v", err)
	}
	if got, err := rebound.Open("test/object", object); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("rebound object: %v", err)
	}
}

func TestXChaChaRepositoryRecoveryAndModePin(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	s, err := store.New(ctx, store.Config{LocalPath: path("repository")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(interface{ Close() error }).Close()
	if err := InitSecretForTest(path("secret")); err != nil {
		t.Fatal(err)
	}
	if err := Keygen(path("private"), path("public")); err != nil {
		t.Fatal(err)
	}
	v, err := InitWithCipher(ctx, s, path("vault"), path("secret"), path("public"), false, EncryptionXChaCha)
	if err != nil || v.Encryption() != EncryptionXChaCha {
		t.Fatalf("XChaCha initialization: %v", err)
	}
	plain := []byte("secret content in an XChaCha backup")
	object, err := v.Seal("test/object", plain)
	if err != nil || bytes.Contains(object, plain) || !bytes.HasPrefix(object, []byte(xchachaMagic)) {
		t.Fatalf("XChaCha object format: %v", err)
	}
	again, err := v.Seal("test/object", plain)
	if err != nil || bytes.Equal(again, object) {
		t.Fatal("XChaCha object reused a nonce")
	}
	if got, err := v.Open("test/object", object); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("XChaCha object unreadable: %v", err)
	}
	if _, err := v.Open("test/other", object); err == nil {
		t.Fatal("wrong object domain accepted")
	}
	for _, index := range []int{len(xchachaMagic), len(xchachaMagic) + saltSize, len(object) - 1} {
		altered := append([]byte(nil), object...)
		altered[index] ^= 1
		if _, err := v.Open("test/object", altered); err == nil {
			t.Fatalf("tampered XChaCha object accepted at %d", index)
		}
	}
	if _, err := InitWithCipher(ctx, s, path("vault"), path("secret"), path("public"), false, EncryptionAES); err == nil {
		t.Fatal("initialized repository accepted a cipher change")
	}
	loaded, err := Load(path("vault"), path("secret"))
	if err != nil || loaded.Encryption() != EncryptionXChaCha {
		t.Fatalf("local reload: %v", err)
	}
	recovered, err := Recover(ctx, s, path("private"), v.Fingerprint())
	if err != nil || recovered.Encryption() != EncryptionXChaCha {
		t.Fatalf("offline recovery: %v", err)
	}
	if got, err := recovered.Open("test/object", object); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("offline restored object: %v", err)
	}
	if err := replacePrivate(path("secret"), []byte("A new phrase for the recovered XChaCha repository\n")); err != nil {
		t.Fatal(err)
	}
	rebound, err := RebindLocal(ctx, s, path("vault"), path("secret"), path("private"), path("public"), v.Fingerprint())
	if err != nil || rebound.Encryption() != EncryptionXChaCha {
		t.Fatalf("local rebind: %v", err)
	}
	if got, err := rebound.Open("test/object", object); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("rebound object: %v", err)
	}
	header, err := s.Get(ctx, recoveryKey)
	if err != nil {
		t.Fatal(err)
	}
	var envelope envelope
	if err := json.Unmarshal(header, &envelope); err != nil {
		t.Fatal(err)
	}
	envelope.Encryption = ""
	alteredHeader, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, recoveryKey); err != nil {
		t.Fatal(err)
	}
	if err := s.PutNew(ctx, recoveryKey, alteredHeader); err != nil {
		t.Fatal(err)
	}
	if _, err := Recover(ctx, s, path("private"), v.Fingerprint()); err == nil {
		t.Fatal("cipher downgrade in recovery envelope accepted")
	}
}

func TestEncryptionNames(t *testing.T) {
	for input, expected := range map[string]string{
		"": EncryptionAES, "on": EncryptionAES, "aes-256": EncryptionAES,
		EncryptionAES: EncryptionAES, "xchacha20": EncryptionXChaCha,
		EncryptionXChaCha: EncryptionXChaCha, EncryptionOff: EncryptionOff,
	} {
		if got, err := NormalizeEncryption(input); err != nil || got != expected {
			t.Fatalf("%q: %q, %v", input, got, err)
		}
	}
	if _, err := NormalizeEncryption("aes-128-gcm"); err == nil {
		t.Fatal("unsupported cipher was accepted")
	}
}

func TestInitRejectsNonemptyAndAliases(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := func(s string) string { return filepath.Join(dir, s) }
	s, err := store.New(ctx, store.Config{LocalPath: path("store")})
	if err != nil {
		t.Fatal(err)
	}
	if err = Keygen(path("private"), path("public")); err != nil {
		t.Fatal(err)
	}
	if err = InitSecretForTest(path("secret")); err != nil {
		t.Fatal(err)
	}
	if err = s.PutNew(ctx, "existing", []byte("unrelated")); err != nil {
		t.Fatal(err)
	}
	if _, err = Init(ctx, s, path("binding"), path("secret"), path("public"), false); err == nil {
		t.Fatal("nonempty prefix accepted")
	}
	if _, err = os.Stat(path("binding")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created binding on failure")
	}
	if _, err = Init(ctx, s, path("secret"), path("secret"), path("public"), false); err == nil {
		t.Fatal("aliased file accepted")
	}
}
func InitSecretForTest(name string) error {
	b := make([]byte, 32)
	rand.Read(b)
	return os.WriteFile(name, b, 0600)
}

// A public, synthetic fixture written with the Go 1.27.4 HPKE implementation.
// This passes even if the current writer changes, and catches read incompatibility.
func TestVersionOneInteroperability(t *testing.T) {
	var fixture struct {
		Fingerprint string
		Envelope    json.RawMessage
		Ciphertext  []byte
	}
	b, err := os.ReadFile("testdata/v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	seed := make([]byte, 64)
	for i := range seed {
		seed[i] = byte(i)
	}
	priv, err := json.Marshal(identity{1, "private", "ML-KEM-1024", seed})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "identity")
	if err = os.WriteFile(path, priv, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := store.New(t.Context(), store.Config{LocalPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutNew(t.Context(), recoveryKey, fixture.Envelope); err != nil {
		t.Fatal(err)
	}
	v, err := Recover(t.Context(), s, path, fixture.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := v.Open("vector", fixture.Ciphertext)
	if err != nil || string(plain) != "sovrel v1 interoperability" {
		t.Fatalf("fixture read: %q, %v", plain, err)
	}
}
