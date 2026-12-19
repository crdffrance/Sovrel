package vault

import (
	"bytes"
	"context"
	"crypto/hpke"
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
			defer s.(interface{ Close() error }).Close()
			key := make([]byte, 32)
			rand.Read(key)
			if mode == "passphrase" {
				key = []byte("A long unique local unlock phrase\n")
			}
			if err = writePrivateFixture(path("secret"), key, 0600); err != nil {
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
	if err := writePrivateFixture(path("secret"), phrase, 0600); err != nil {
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
	defer s.(interface{ Close() error }).Close()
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
	return writePrivateFixture(name, b, 0600)
}

func TestInitRejectsShortPassphraseBeforeWritingBinding(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	name := func(base string) string { return filepath.Join(dir, base) }
	s, err := store.New(ctx, store.Config{LocalPath: name("repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(interface{ Close() error }).Close()
	if err := Keygen(name("private"), name("public")); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFixture(name("secret"), []byte("short phrase\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := InitWithCipher(ctx, s, name("binding"), name("secret"), name("public"), true, EncryptionAES); err == nil {
		t.Fatal("short passphrase was accepted for a new repository")
	}
	if _, err := os.Lstat(name("binding")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("binding was written despite weak phrase: %v", err)
	}
	if _, err := s.Get(ctx, recoveryKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("remote recovery header was written despite weak phrase: %v", err)
	}
}

func TestExistingShortPassphraseRemainsReadable(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	name := func(base string) string { return filepath.Join(dir, base) }
	s, err := store.New(ctx, store.Config{LocalPath: name("repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(interface{ Close() error }).Close()
	if err := Keygen(name("private"), name("public")); err != nil {
		t.Fatal(err)
	}
	oldPhrase := []byte("A long unique original phrase\n")
	if err := writePrivateFixture(name("secret"), oldPhrase, 0600); err != nil {
		t.Fatal(err)
	}
	v, err := InitWithCipher(ctx, s, name("binding"), name("secret"), name("public"), true, EncryptionAES)
	if err != nil {
		t.Fatal(err)
	}
	b, err := readBinding(name("binding"))
	if err != nil {
		t.Fatal(err)
	}
	e, err := readEnvelope(b.RepoEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	master, err := unwrapSecret(b, e.ID, bytes.TrimSuffix(oldPhrase, []byte("\n")))
	if err != nil {
		t.Fatal(err)
	}
	short := []byte("old short")
	if _, err := rand.Read(b.Salt); err != nil {
		t.Fatal(err)
	}
	aead, err := newAEAD(localKEK(short, b.Salt))
	if err != nil {
		t.Fatal(err)
	}
	b.Wrapped = aead.Seal(nil, nil, master, info(e.ID))
	encoded, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := replacePrivate(name("binding"), encoded); err != nil {
		t.Fatal(err)
	}
	if err := replacePrivate(name("secret"), append(short, '\n')); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(name("binding"), name("secret"))
	if err != nil || loaded.Fingerprint() != v.Fingerprint() {
		t.Fatalf("existing short passphrase was rejected: %v", err)
	}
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
	if err = writePrivateFixture(path, priv, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := store.New(t.Context(), store.Config{LocalPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(interface{ Close() error }).Close()
	if err = s.PutNew(t.Context(), recoveryKey, fixture.Envelope); err != nil {
		t.Fatal(err)
	}
	// Legacy recovery needs a committed object to distinguish AES from the
	// unencrypted mode, which formerly shared the same HPKE context.
	e, err := readEnvelope(fixture.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	privateKey, err := hpke.MLKEM1024().NewPrivateKey(seed)
	if err != nil {
		t.Fatal(err)
	}
	master, err := hpke.Open(privateKey, hpke.HKDFSHA256(), hpke.AES256GCM(), info(e.ID), e.Cipher)
	if err != nil {
		t.Fatal(err)
	}
	legacy := createVaultCipher(master, e.ID, fixture.Envelope, EncryptionAES)
	commitID := strings.Repeat("a", 64)
	commitKey := "commits/" + commitID
	commit, err := legacy.Seal(commitKey, []byte(commitID))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutNew(t.Context(), commitKey, commit); err != nil {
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

func TestRecoveryModeCannotBeChangedBetweenAESAndOff(t *testing.T) {
	for _, mode := range []string{EncryptionAES, EncryptionOff} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			name := func(base string) string { return filepath.Join(dir, base) }
			s, err := store.New(ctx, store.Config{LocalPath: name("repo")})
			if err != nil {
				t.Fatal(err)
			}
			defer s.(interface{ Close() error }).Close()
			if err := Keygen(name("private"), name("public")); err != nil {
				t.Fatal(err)
			}
			if err := InitSecretForTest(name("secret")); err != nil {
				t.Fatal(err)
			}
			v, err := InitWithCipher(ctx, s, name("binding"), name("secret"), name("public"), false, mode)
			if err != nil {
				t.Fatal(err)
			}
			header, err := s.Get(ctx, recoveryKey)
			if err != nil {
				t.Fatal(err)
			}
			e, err := readEnvelope(header)
			if err != nil || e.Encryption != mode {
				t.Fatalf("new recovery mode is not explicit: %q, %v", e.Encryption, err)
			}
			if _, err := Recover(ctx, s, name("private"), v.Fingerprint()); err != nil {
				t.Fatalf("original recovery: %v", err)
			}
			if mode == EncryptionAES {
				e.Encryption = EncryptionOff
			} else {
				e.Encryption = EncryptionAES
			}
			altered, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Delete(ctx, recoveryKey); err != nil {
				t.Fatal(err)
			}
			if err := s.PutNew(ctx, recoveryKey, altered); err != nil {
				t.Fatal(err)
			}
			if _, err := Recover(ctx, s, name("private"), v.Fingerprint()); err == nil {
				t.Fatal("recovery accepted a modified encryption mode")
			}
		})
	}
}

func TestLegacyRecoveryModesRequireAuthenticatedCommit(t *testing.T) {
	for _, mode := range []string{EncryptionAES, EncryptionOff} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			name := func(base string) string { return filepath.Join(dir, base) }
			s, err := store.New(ctx, store.Config{LocalPath: name("repo")})
			if err != nil {
				t.Fatal(err)
			}
			defer s.(interface{ Close() error }).Close()
			if err := Keygen(name("private"), name("public")); err != nil {
				t.Fatal(err)
			}
			identity, err := readIdentity(name("public"), "public")
			if err != nil {
				t.Fatal(err)
			}
			publicKey, err := hpke.MLKEM1024().NewPublicKey(identity.Key)
			if err != nil {
				t.Fatal(err)
			}
			master, repoID := bytes.Repeat([]byte{0x51}, 32), bytes.Repeat([]byte{0x27}, 32)
			ciphertext, err := hpke.Seal(publicKey, hpke.HKDFSHA256(), hpke.AES256GCM(), info(repoID), master)
			if err != nil {
				t.Fatal(err)
			}
			legacyMode := ""
			if mode == EncryptionOff {
				legacyMode = EncryptionOff
			}
			header, err := json.Marshal(envelope{Version: 1, Suite: suite, ID: repoID, Cipher: ciphertext, Encryption: legacyMode})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutNew(ctx, recoveryKey, header); err != nil {
				t.Fatal(err)
			}
			v := createVaultCipher(master, repoID, header, mode)
			if _, err := Recover(ctx, s, name("private"), v.Fingerprint()); err == nil {
				t.Fatal("empty legacy repository is ambiguous but recovered")
			}
			id := strings.Repeat("b", 64)
			key := "commits/" + id
			commit, err := v.Seal(key, []byte(id))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutNew(ctx, key, commit); err != nil {
				t.Fatal(err)
			}
			if _, err := Recover(ctx, s, name("private"), v.Fingerprint()); err != nil {
				t.Fatalf("legacy backup no longer recovers: %v", err)
			}
			if mode == EncryptionAES {
				legacyMode = EncryptionOff
			} else {
				legacyMode = ""
			}
			var altered envelope
			if err := json.Unmarshal(header, &altered); err != nil {
				t.Fatal(err)
			}
			altered.Encryption = legacyMode
			modified, err := json.Marshal(altered)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Delete(ctx, recoveryKey); err != nil {
				t.Fatal(err)
			}
			if err := s.PutNew(ctx, recoveryKey, modified); err != nil {
				t.Fatal(err)
			}
			if _, err := Recover(ctx, s, name("private"), v.Fingerprint()); err == nil {
				t.Fatal("legacy recovery accepted a forged AES/off mode")
			}
		})
	}
}
