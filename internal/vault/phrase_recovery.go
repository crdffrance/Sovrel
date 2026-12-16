package vault

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"sovrel.local/sovrel/internal/store"
)

// The repository master key remains random. This second, immutable envelope
// lets a user recover it with the original phrase after losing the local vault.
// The offline recovery identity remains an independent alternative.
const phraseRecoveryKey = "repo/phrase-recovery-v1"
const phraseRecoverySuite = "Argon2id-3-65536-4/AES-256-GCM"

var ErrPhraseRecoveryUnavailable = errors.New("this repository has no phrase recovery; use its recovery kit")

type phraseRecoveryEnvelope struct {
	Version      int    `json:"version"`
	Suite        string `json:"suite"`
	HeaderDigest []byte `json:"header_sha256"`
	Encryption   string `json:"encryption"`
	Salt         []byte `json:"salt"`
	Wrapped      []byte `json:"wrapped_master"`
}

func phraseRecoveryAAD(header []byte, encryption string) []byte {
	digest := sha256.Sum256(header)
	aad := append([]byte("sovrel/phrase-recovery-v1\x00"), digest[:]...)
	return append(aad, []byte(encryption)...)
}

func readPhraseRecovery(data []byte) (phraseRecoveryEnvelope, error) {
	var e phraseRecoveryEnvelope
	if len(data) > 4096 || json.Unmarshal(data, &e) != nil || e.Version != 1 ||
		e.Suite != phraseRecoverySuite || len(e.HeaderDigest) != 32 ||
		(e.Encryption != EncryptionAES && e.Encryption != EncryptionOff && e.Encryption != EncryptionXChaCha) ||
		len(e.Salt) != 16 || len(e.Wrapped) != 12+32+16 {
		return e, ErrRecoveryEnvelope
	}
	return e, nil
}

// PhraseRecoveryAvailable inspects the read-only repository metadata without
// deriving a key. A missing record means that the recovery kit is still needed.
func PhraseRecoveryAvailable(ctx context.Context, s store.Store) (bool, error) {
	id, err := PhraseRecoveryID(ctx, s)
	return id != "", err
}

// RecoveryID identifies a particular immutable recovery header, even when
// multiple repositories use the same offline identity.
func (v *Vault) RecoveryID() string { return fmt.Sprintf("%x", v.headerDigest) }

// PhraseRecoveryID is an untrusted keyring lookup hint until the vault is opened.
func PhraseRecoveryID(ctx context.Context, s store.Store) (string, error) {
	header, err := s.Get(ctx, recoveryKey)
	if err != nil {
		return "", err
	}
	legacy, err := readEnvelope(header)
	if err != nil {
		return "", err
	}
	data, err := s.Get(ctx, phraseRecoveryKey)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	e, err := readPhraseRecovery(data)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(header)
	if !hmac.Equal(e.HeaderDigest, digest[:]) || legacy.Encryption != "" && legacy.Encryption != e.Encryption {
		return "", ErrRecoveryMismatch
	}
	return fmt.Sprintf("%x", digest), nil
}

// RecoverWithPhrase opens a repository using only its original phrase and the
// remote repository. A repository initialized before this format must first be
// enrolled from a machine that still has its local vault, or use its kit.
func RecoverWithPhrase(ctx context.Context, s store.Store, phrase []byte) (*Vault, error) {
	if err := ValidatePassphrase(phrase); err != nil {
		return nil, err
	}
	header, err := s.Get(ctx, recoveryKey)
	if err != nil {
		return nil, err
	}
	legacy, err := readEnvelope(header)
	if err != nil {
		return nil, err
	}
	data, err := s.Get(ctx, phraseRecoveryKey)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrPhraseRecoveryUnavailable
	}
	if err != nil {
		return nil, err
	}
	e, err := readPhraseRecovery(data)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(header)
	if !hmac.Equal(e.HeaderDigest, digest[:]) {
		return nil, fmt.Errorf("%w: repository header changed", ErrRecoveryMismatch)
	}
	if legacy.Encryption != "" && legacy.Encryption != e.Encryption {
		return nil, ErrRecoveryMismatch
	}
	k := localKEK(phrase, e.Salt)
	defer clear(k)
	a, err := newAEAD(k)
	if err != nil {
		return nil, err
	}
	master, err := a.Open(nil, nil, e.Wrapped, phraseRecoveryAAD(header, e.Encryption))
	if err != nil || len(master) != 32 {
		return nil, fmt.Errorf("%w: incorrect phrase or damaged recovery envelope", ErrRecoveryMismatch)
	}
	defer clear(master)
	v := createVaultCipher(master, legacy.ID, header, e.Encryption)
	return v, nil
}

func RecoverWithPhraseFile(ctx context.Context, s store.Store, filename string) (*Vault, error) {
	phrase, err := readSecret(filename, true)
	if err != nil {
		return nil, err
	}
	defer clear(phrase)
	return RecoverWithPhrase(ctx, s, phrase)
}

// EnsurePhraseRecovery enrolls both new and older phrase-based repositories.
// Existing backups and the original recovery envelope are never rewritten.
func EnsurePhraseRecovery(ctx context.Context, s store.Store, localPath, secretPath string) error {
	b, err := readBinding(localPath)
	if err != nil {
		return err
	}
	if b.Mode != "passphrase" {
		return errors.New("local vault is not in phrase mode")
	}
	v, err := Load(localPath, secretPath)
	if err != nil {
		return err
	}
	if err := Validate(ctx, s, v); err != nil {
		return err
	}
	phrase, err := readSecret(secretPath, true)
	if err != nil {
		return err
	}
	defer clear(phrase)
	if err := ValidatePassphrase(phrase); err != nil {
		return err
	}
	verifyExisting := func() error {
		recovered, err := RecoverWithPhrase(ctx, s, phrase)
		if err != nil {
			return err
		}
		if !hmac.Equal([]byte(recovered.Fingerprint()), []byte(v.Fingerprint())) {
			return ErrRecoveryMismatch
		}
		return nil
	}
	if _, err := s.Get(ctx, phraseRecoveryKey); err == nil {
		return verifyExisting()
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	header, err := s.Get(ctx, recoveryKey)
	if err != nil {
		return err
	}
	e, err := readEnvelope(header)
	if err != nil {
		return err
	}
	master, err := unwrapSecret(b, e.ID, phrase)
	if err != nil {
		return err
	}
	defer clear(master)
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	k := localKEK(phrase, salt)
	a, err := newAEAD(k)
	clear(k)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(header)
	data, err := json.Marshal(phraseRecoveryEnvelope{
		Version: 1, Suite: phraseRecoverySuite, HeaderDigest: digest[:], Encryption: v.Encryption(), Salt: salt,
		Wrapped: a.Seal(nil, nil, master, phraseRecoveryAAD(header, v.Encryption())),
	})
	if err != nil {
		return err
	}
	if err := s.PutNew(ctx, phraseRecoveryKey, data); err != nil && !errors.Is(err, store.ErrExists) {
		return err
	}
	if err := verifyExisting(); err != nil {
		return err
	}
	// Do not retain serialized key material in process memory longer than needed.
	clear(data)
	return nil
}
