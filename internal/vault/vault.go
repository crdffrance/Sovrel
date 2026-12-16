package vault

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/hpke"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"sovrel.local/sovrel/internal/store"
)

const recoveryKey = "repo/recovery-v1"
const suite = "ML-KEM-1024/HKDF-SHA256/AES-256-GCM"

var (
	ErrRecoveryEnvelope    = errors.New("invalid or unsupported repository recovery envelope")
	ErrRecoveryPrivateKey  = errors.New("invalid or unreadable recovery private key")
	ErrRecoveryFingerprint = errors.New("the offline repository fingerprint must contain 64 hexadecimal characters")
	ErrRecoveryMismatch    = errors.New("cannot unlock this repository with the supplied recovery credentials")
)

type identity struct {
	Version   int    `json:"version"`
	Type      string `json:"type"`
	Algorithm string `json:"algorithm"`
	Key       []byte `json:"key"`
}
type envelope struct {
	Version    int    `json:"version"`
	Suite      string `json:"suite"`
	ID         []byte `json:"repository_id"`
	Cipher     []byte `json:"ciphertext"`
	Encryption string `json:"encryption,omitempty"`
}
type binding struct {
	Version      int    `json:"version"`
	Mode         string `json:"mode"`
	RepoEnvelope []byte `json:"recovery_envelope"`
	Fingerprint  string `json:"fingerprint"`
	PublicDigest []byte `json:"recipient_hash"`
	Salt         []byte `json:"argon2id_salt,omitempty"`
	Wrapped      []byte `json:"wrapped_secret,omitempty"`
	Encryption   string `json:"encryption,omitempty"`
}

func Keygen(privatePath, publicPath string) error {
	if err := distinct(privatePath, publicPath); err != nil {
		return err
	}
	// Check both outputs before generation. The atomic creates still handle races.
	for _, name := range []string{privatePath, publicPath} {
		if _, err := os.Lstat(name); err == nil {
			return fmt.Errorf("%s: %w", name, os.ErrExist)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	priv, err := hpke.MLKEM1024().GenerateKey()
	if err != nil {
		return err
	}
	keyBytes, err := priv.Bytes()
	if err != nil {
		return err
	}
	defer clear(keyBytes)
	private, err := json.Marshal(identity{1, "private", "ML-KEM-1024", keyBytes})
	if err != nil {
		return err
	}
	defer clear(private)
	public, err := json.Marshal(identity{1, "public", "ML-KEM-1024", priv.PublicKey().Bytes()})
	if err != nil {
		return err
	}
	if err = writeNew(privatePath, private, 0600); err != nil {
		return err
	}
	if err = writeNew(publicPath, public, 0644); err != nil {
		return fmt.Errorf("private key saved; failed to write public key: %w", err)
	}
	return nil
}

func readIdentity(name, kind string) (identity, error) {
	var id identity
	b, err := readFile(name, kind == "private")
	if err != nil {
		return id, err
	}
	defer clear(b)
	if err = json.Unmarshal(b, &id); err != nil {
		return id, fmt.Errorf("invalid recovery %s key", kind)
	}
	if id.Version != 1 || id.Type != kind || id.Algorithm != "ML-KEM-1024" {
		return id, fmt.Errorf("expected a version 1 ML-KEM-1024 %s key", kind)
	}
	return id, nil
}

const v1RecoveryPrefix = "\x72\x75\x73\x74\x69\x63/recovery/v1/"

func info(id []byte) []byte { return append([]byte(v1RecoveryPrefix+suite+"\x00"), id...) }

func recoveryInfo(id []byte, encryption string) []byte {
	base := info(id)
	if encryption != "" {
		return append(base, []byte("/"+encryption)...)
	}
	return base // legacy AES and unencrypted envelopes shared this context
}

func readEnvelope(b []byte) (envelope, error) {
	var e envelope
	if len(b) > 16<<10 || json.Unmarshal(b, &e) != nil || e.Version != 1 || e.Suite != suite || len(e.ID) != 32 || len(e.Cipher) != mlkem.CiphertextSize1024+32+16 || (e.Encryption != "" && e.Encryption != EncryptionAES && e.Encryption != EncryptionOff && e.Encryption != EncryptionXChaCha) {
		return e, ErrRecoveryEnvelope
	}
	return e, nil
}

func readSecret(name string, phrase bool) ([]byte, error) {
	b, err := readFile(name, true)
	if err != nil {
		return nil, err
	}
	if phrase {
		b = bytes.TrimSuffix(b, []byte("\n"))
		b = bytes.TrimSuffix(b, []byte("\r"))
		if len(b) == 0 {
			return nil, errors.New("empty passphrase")
		}
	} else if len(b) != 32 {
		return nil, errors.New("repository key file must contain exactly 32 random binary bytes")
	}
	return b, nil
}

func localKEK(pass, salt []byte) []byte { return argon2.IDKey(pass, salt, 3, 64*1024, 4, 32) }

func Init(ctx context.Context, s store.Store, localPath, secretPath, publicPath string, passphrase bool) (*Vault, error) {
	return InitWithEncryption(ctx, s, localPath, secretPath, publicPath, passphrase, true)
}

func InitWithEncryption(ctx context.Context, s store.Store, localPath, secretPath, publicPath string, passphrase, encrypted bool) (*Vault, error) {
	mode := EncryptionOff
	if encrypted {
		mode = EncryptionAES
	}
	return InitWithCipher(ctx, s, localPath, secretPath, publicPath, passphrase, mode)
}

func InitWithCipher(ctx context.Context, s store.Store, localPath, secretPath, publicPath string, passphrase bool, selectedCipher string) (*Vault, error) {
	cipher, err := NormalizeEncryption(selectedCipher)
	if err != nil {
		return nil, err
	}
	if err := distinct(localPath, secretPath, publicPath); err != nil {
		return nil, err
	}
	id, err := readIdentity(publicPath, "public")
	if err != nil {
		return nil, err
	}
	pub, err := hpke.MLKEM1024().NewPublicKey(id.Key)
	if err != nil {
		return nil, err
	}
	publicDigest := sha256.Sum256(id.Key)
	mode := "raw"
	if passphrase {
		mode = "passphrase"
	}
	encryption := cipher
	// Write the local binding before uploading the envelope: network failures
	// can be retried with the identical secret and ciphertext.
	b, err := readBinding(localPath)
	if errors.Is(err, os.ErrNotExist) {
		keys, e := s.List(ctx, "")
		if e != nil {
			return nil, e
		}
		if len(keys) != 0 {
			return nil, errors.New("repository prefix must be empty for initialization")
		}
		input, e := readSecret(secretPath, passphrase)
		if e != nil {
			return nil, e
		}
		defer clear(input)
		if passphrase {
			if e := ValidatePassphrase(input); e != nil {
				return nil, e
			}
		}
		master := input
		b = binding{Version: 1, Mode: mode, PublicDigest: publicDigest[:], Encryption: encryption}
		repoID := make([]byte, 32)
		if _, e := rand.Read(repoID); e != nil {
			return nil, e
		}
		if passphrase {
			master = make([]byte, 32)
			defer clear(master)
			if _, e := rand.Read(master); e != nil {
				return nil, e
			}
			b.Salt = make([]byte, 16)
			if _, e := rand.Read(b.Salt); e != nil {
				return nil, e
			}
			k := localKEK(input, b.Salt)
			defer clear(k)
			a, e := newAEAD(k)
			if e != nil {
				return nil, e
			}
			b.Wrapped = a.Seal(nil, nil, master, info(repoID))
		}
		ct, e := hpke.Seal(pub, hpke.HKDFSHA256(), hpke.AES256GCM(), recoveryInfo(repoID, encryption), master)
		if e != nil {
			return nil, e
		}
		b.RepoEnvelope, e = json.Marshal(envelope{Version: 1, Suite: suite, ID: repoID, Cipher: ct, Encryption: encryption})
		if e != nil {
			return nil, e
		}
		b.Fingerprint = createVaultCipher(master, repoID, b.RepoEnvelope, cipher).Fingerprint()
		data, e := json.Marshal(b)
		if e != nil {
			return nil, e
		}
		if e = writeNew(localPath, data, 0600); e != nil {
			return nil, e
		}
	} else if err != nil {
		return nil, err
	}
	storedCipher, cipherErr := NormalizeEncryption(b.Encryption)
	if b.Mode != mode || cipherErr != nil || storedCipher != cipher || !hmac.Equal(b.PublicDigest, publicDigest[:]) {
		return nil, errors.New("local binding uses a different recipient, secret mode or encryption mode")
	}
	v, err := Load(localPath, secretPath)
	if err != nil {
		return nil, err
	}
	header, err := s.Get(ctx, recoveryKey)
	if errors.Is(err, store.ErrNotFound) {
		// In particular, do not plant a header in a different, nonempty bucket
		// when retrying initialization with an existing local binding.
		keys, e := s.List(ctx, "")
		if e != nil {
			return nil, e
		}
		if len(keys) != 0 {
			return nil, errors.New("repository prefix is not empty")
		}
		if e = s.PutNew(ctx, recoveryKey, b.RepoEnvelope); e != nil && !errors.Is(e, store.ErrExists) {
			return nil, e
		}
		header, err = s.Get(ctx, recoveryKey)
	}
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(header, b.RepoEnvelope) {
		return nil, errors.New("remote repository does not match local binding")
	}
	if passphrase {
		if err := EnsurePhraseRecovery(ctx, s, localPath, secretPath); err != nil {
			return nil, fmt.Errorf("enable recovery by phrase: %w", err)
		}
	}
	return v, nil
}

func readBinding(name string) (binding, error) {
	var b binding
	data, err := readFile(name, true)
	if err != nil {
		return b, err
	}
	if err = json.Unmarshal(data, &b); err != nil || b.Version != 1 || (b.Mode != "raw" && b.Mode != "passphrase") || (b.Encryption != "" && b.Encryption != EncryptionAES && b.Encryption != EncryptionOff && b.Encryption != EncryptionXChaCha) {
		return b, errors.New("invalid local repository binding")
	}
	return b, nil
}

func LocalEncryption(localPath string) (string, error) {
	b, err := readBinding(localPath)
	if err != nil {
		return "", err
	}
	e, err := readEnvelope(b.RepoEnvelope)
	if err != nil {
		return "", err
	}
	if b.Encryption != e.Encryption {
		return "", errors.New("local binding encryption mode does not match repository envelope")
	}
	return NormalizeEncryption(e.Encryption)
}
func Load(localPath, secretPath string) (*Vault, error) {
	if err := distinct(localPath, secretPath); err != nil {
		return nil, err
	}
	b, err := readBinding(localPath)
	if err != nil {
		return nil, err
	}
	e, err := readEnvelope(b.RepoEnvelope)
	if err != nil {
		return nil, err
	}
	if b.Encryption != e.Encryption {
		return nil, errors.New("local binding encryption mode does not match repository envelope")
	}
	input, err := readFile(secretPath, true)
	if err != nil {
		return nil, err
	}
	defer clear(input)
	master := input
	unwrappedKey := false
	if b.Mode == "passphrase" || len(b.Wrapped) != 0 {
		phrase := bytes.TrimSuffix(bytes.TrimSuffix(input, []byte("\n")), []byte("\r"))
		unwrapped, unlockErr := unwrapSecret(b, e.ID, phrase)
		if unlockErr == nil {
			master = unwrapped
			unwrappedKey = true
		} else if b.Mode != "raw" || len(input) != 32 {
			return nil, unlockErr
		}
	}
	if b.Mode == "raw" && len(master) != 32 {
		return nil, errors.New("repository key file must contain exactly 32 random binary bytes")
	}
	if unwrappedKey {
		defer clear(master)
	}
	cipher, _ := NormalizeEncryption(e.Encryption) // validated by readEnvelope
	v := createVaultCipher(master, e.ID, b.RepoEnvelope, cipher)
	if !hmac.Equal([]byte(b.Fingerprint), []byte(v.fingerprint)) {
		return nil, errors.New("secret does not match local repository")
	}
	return v, nil
}

func unwrapSecret(b binding, repoID, phrase []byte) ([]byte, error) {
	if len(b.Salt) != 16 || len(b.Wrapped) != 12+32+16 {
		return nil, errors.New("invalid passphrase vault")
	}
	k := localKEK(phrase, b.Salt)
	defer clear(k)
	a, err := newAEAD(k)
	if err != nil {
		return nil, err
	}
	master, err := a.Open(nil, nil, b.Wrapped, info(repoID))
	if err != nil || len(master) != 32 {
		return nil, errors.New("could not unlock local vault")
	}
	return master, nil
}

// ConvertSecret rewraps the existing repository key in a local passphrase.
// A raw binding with a wrapped key is an intermediate state accepted with
// either the old binary secret or the new phrase, so interrupted conversions
// can be resumed without changing the remote repository identity.
func ConvertSecret(localPath, secretPath string, phrase []byte) (*Vault, error) {
	if err := ValidatePassphrase(phrase); err != nil {
		return nil, err
	}
	before, err := Load(localPath, secretPath)
	if err != nil {
		return nil, err
	}
	b, err := readBinding(localPath)
	if err != nil {
		return nil, err
	}
	e, err := readEnvelope(b.RepoEnvelope)
	if err != nil {
		return nil, err
	}
	oldSecret, err := readFile(secretPath, true)
	if err != nil {
		return nil, err
	}
	defer clear(oldSecret)
	currentPhrase := bytes.TrimSuffix(bytes.TrimSuffix(oldSecret, []byte("\n")), []byte("\r"))
	if b.Mode == "passphrase" {
		if !bytes.Equal(currentPhrase, phrase) {
			return nil, errors.New("local vault already uses a different passphrase")
		}
		return before, nil
	}
	master := oldSecret
	rawMaster := true
	if len(b.Wrapped) != 0 {
		if unwrapped, err := unwrapSecret(b, e.ID, currentPhrase); err == nil {
			defer clear(unwrapped)
			if !bytes.Equal(currentPhrase, phrase) {
				return nil, errors.New("conversion is waiting for its original passphrase; retry with that passphrase")
			}
			master = unwrapped
			rawMaster = false
		}
	}
	if rawMaster && len(oldSecret) != 32 {
		return nil, errors.New("cannot resume conversion: local secret is neither the old binary key nor the new passphrase")
	}
	if len(b.Wrapped) == 0 || rawMaster {
		b.Salt = make([]byte, 16)
		if _, err = rand.Read(b.Salt); err != nil {
			return nil, err
		}
		k := localKEK(phrase, b.Salt)
		a, aeadErr := newAEAD(k)
		clear(k)
		if aeadErr != nil {
			return nil, aeadErr
		}
		b.Wrapped = a.Seal(nil, nil, master, info(e.ID))
		encoded, marshalErr := json.Marshal(b)
		if marshalErr != nil {
			return nil, marshalErr
		}
		if err = replacePrivate(localPath, encoded); err != nil {
			return nil, err
		}
		if _, err = Load(localPath, secretPath); err != nil {
			return nil, err
		}
	}
	if rawMaster {
		content := append(append([]byte(nil), phrase...), '\n')
		err = replacePrivate(secretPath, content)
		clear(content)
		if err != nil {
			return nil, err
		}
	}
	converted, err := Load(localPath, secretPath)
	if err != nil || converted == nil || converted.Fingerprint() != before.Fingerprint() {
		return nil, errors.New("local vault verification failed after secret replacement")
	}
	b.Mode = "passphrase"
	encoded, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	if err = replacePrivate(localPath, encoded); err != nil {
		return nil, err
	}
	converted, err = Load(localPath, secretPath)
	if err != nil || converted == nil || converted.Fingerprint() != before.Fingerprint() {
		return nil, errors.New("local vault verification failed after conversion")
	}
	return converted, nil
}

// ValidatePassphrase checks the same UTF-8 character minimum and encoded
// byte limit for both setup and recovery, before writing any secret.
func ValidatePassphrase(phrase []byte) error {
	if !utf8.Valid(phrase) || utf8.RuneCount(phrase) < 24 || len(phrase) > 4096 || bytes.ContainsAny(phrase, "\x00\r\n") {
		return errors.New("passphrase must contain at least 24 characters, at most 4096 UTF-8 bytes and no line breaks")
	}
	return nil
}

func Validate(ctx context.Context, s store.Store, v *Vault) error {
	b, err := s.Get(ctx, recoveryKey)
	if err != nil {
		return err
	}
	if sha256.Sum256(b) != v.headerDigest {
		return errors.New("unexpected remote repository identity")
	}
	return nil
}

// CheckRecoveryHeader checks that the repository exposes a supported envelope.
// Recover authenticates it against the original private key and fingerprint.
func CheckRecoveryHeader(ctx context.Context, s store.Store) error {
	header, err := s.Get(ctx, recoveryKey)
	if err != nil {
		return err
	}
	_, err = readEnvelope(header)
	return err
}

func ReadRecoveryFingerprint(name string) (string, error) {
	data, err := readFile(name, false)
	return strings.TrimSpace(string(data)), err
}

func Recover(ctx context.Context, s store.Store, privatePath, fingerprint string) (*Vault, error) {
	fingerprint = strings.ToLower(strings.TrimSpace(fingerprint))
	if len(fingerprint) != 64 {
		return nil, ErrRecoveryFingerprint
	}
	if _, err := hex.DecodeString(fingerprint); err != nil {
		return nil, ErrRecoveryFingerprint
	}
	id, err := readIdentity(privatePath, "private")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRecoveryPrivateKey, err)
	}
	defer clear(id.Key)
	priv, err := hpke.MLKEM1024().NewPrivateKey(id.Key)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRecoveryPrivateKey, err)
	}
	header, err := s.Get(ctx, recoveryKey)
	if err != nil {
		return nil, err
	}
	e, err := readEnvelope(header)
	if err != nil {
		return nil, err
	}
	master, err := hpke.Open(priv, hpke.HKDFSHA256(), hpke.AES256GCM(), recoveryInfo(e.ID, e.Encryption), e.Cipher)
	legacyOff := false
	if err != nil && e.Encryption == EncryptionOff {
		// Old unencrypted repositories used the same HPKE context as AES.
		// A remote attacker can also rewrite an old AES header to say "off",
		// so accepting the legacy context requires a committed object below.
		master, err = hpke.Open(priv, hpke.HKDFSHA256(), hpke.AES256GCM(), info(e.ID), e.Cipher)
		legacyOff = err == nil
	}
	if err != nil || len(master) != 32 {
		return nil, fmt.Errorf("%w: cannot decrypt recovery envelope", ErrRecoveryMismatch)
	}
	defer clear(master)
	cipher, _ := NormalizeEncryption(e.Encryption) // validated by readEnvelope
	v := createVaultCipher(master, e.ID, header, cipher)
	if e.Encryption == "" || legacyOff {
		if err := verifyLegacyRecoveryMode(ctx, s, v); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrRecoveryMismatch, err)
		}
	}
	if !hmac.Equal([]byte(v.Fingerprint()), []byte(fingerprint)) {
		return nil, fmt.Errorf("%w: recovery fingerprint mismatch", ErrRecoveryMismatch)
	}
	return v, nil
}

// Old AES and unencrypted recovery envelopes used identical HPKE context.
// A committed marker is independent authenticated evidence of the actual
// object mode. Without one, recovery after losing the local binding is
// ambiguous and must fail closed instead of potentially writing cleartext.
func verifyLegacyRecoveryMode(ctx context.Context, s store.Store, v *Vault) error {
	keys, err := s.List(ctx, "commits/")
	if err != nil {
		return err
	}
	const maxCandidates = 64
	checked := 0
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		id, ok := strings.CutPrefix(key, "commits/")
		if !ok || len(id) != 64 || strings.ToLower(id) != id {
			continue
		}
		if _, err := hex.DecodeString(id); err != nil {
			continue
		}
		if checked == maxCandidates {
			break
		}
		checked++
		sealed, err := s.Get(ctx, key) // Store bounds commits to 1 KiB.
		if err != nil {
			continue
		}
		plain, err := v.Open(key, sealed)
		if err == nil && bytes.Equal(plain, []byte(id)) {
			return nil
		}
	}
	return errors.New("legacy recovery mode cannot be authenticated by a committed snapshot")
}
