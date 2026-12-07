package vault

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/hpke"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"golang.org/x/crypto/argon2"
	"sovrel.local/sovrel/internal/store"
)

const recoveryKey = "repo/recovery-v1"
const suite = "ML-KEM-1024/HKDF-SHA256/AES-256-GCM"

type identity struct {
	Version   int    `json:"version"`
	Type      string `json:"type"`
	Algorithm string `json:"algorithm"`
	Key       []byte `json:"key"`
}
type envelope struct {
	Version int    `json:"version"`
	Suite   string `json:"suite"`
	ID      []byte `json:"repository_id"`
	Cipher  []byte `json:"ciphertext"`
}
type binding struct {
	Version      int    `json:"version"`
	Mode         string `json:"mode"`
	RepoEnvelope []byte `json:"recovery_envelope"`
	Fingerprint  string `json:"fingerprint"`
	PublicDigest []byte `json:"recipient_hash"`
	Salt         []byte `json:"argon2id_salt,omitempty"`
	Wrapped      []byte `json:"wrapped_secret,omitempty"`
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

func readEnvelope(b []byte) (envelope, error) {
	var e envelope
	if len(b) > 16<<10 || json.Unmarshal(b, &e) != nil || e.Version != 1 || e.Suite != suite || len(e.ID) != 32 || len(e.Cipher) != mlkem.CiphertextSize1024+32+16 {
		return e, errors.New("invalid or unsupported repository recovery envelope")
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
		master := input
		b = binding{Version: 1, Mode: mode, PublicDigest: publicDigest[:]}
		repoID := make([]byte, 32)
		rand.Read(repoID)
		if passphrase {
			master = make([]byte, 32)
			rand.Read(master)
			defer clear(master)
			b.Salt = make([]byte, 16)
			rand.Read(b.Salt)
			k := localKEK(input, b.Salt)
			defer clear(k)
			a, e := newAEAD(k)
			if e != nil {
				return nil, e
			}
			b.Wrapped = a.Seal(nil, nil, master, info(repoID))
		}
		ct, e := hpke.Seal(pub, hpke.HKDFSHA256(), hpke.AES256GCM(), info(repoID), master)
		if e != nil {
			return nil, e
		}
		b.RepoEnvelope, e = json.Marshal(envelope{1, suite, repoID, ct})
		if e != nil {
			return nil, e
		}
		b.Fingerprint = createVault(master, repoID, b.RepoEnvelope).Fingerprint()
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
	if b.Mode != mode || !hmac.Equal(b.PublicDigest, publicDigest[:]) {
		return nil, errors.New("local binding uses a different recipient or secret mode")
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
	return v, nil
}

func readBinding(name string) (binding, error) {
	var b binding
	data, err := readFile(name, true)
	if err != nil {
		return b, err
	}
	if err = json.Unmarshal(data, &b); err != nil || b.Version != 1 || (b.Mode != "raw" && b.Mode != "passphrase") {
		return b, errors.New("invalid local repository binding")
	}
	return b, nil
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
	input, err := readSecret(secretPath, b.Mode == "passphrase")
	if err != nil {
		return nil, err
	}
	defer clear(input)
	master := input
	if b.Mode == "passphrase" {
		if len(b.Salt) != 16 || len(b.Wrapped) != 12+32+16 {
			return nil, errors.New("invalid passphrase vault")
		}
		k := localKEK(input, b.Salt)
		defer clear(k)
		a, err := newAEAD(k)
		if err != nil {
			return nil, err
		}
		master, err = a.Open(nil, nil, b.Wrapped, info(e.ID))
		if err != nil {
			return nil, errors.New("could not unlock local vault")
		}
		defer clear(master)
	}
	v := createVault(master, e.ID, b.RepoEnvelope)
	if !hmac.Equal([]byte(b.Fingerprint), []byte(v.fingerprint)) {
		return nil, errors.New("secret does not match local repository")
	}
	return v, nil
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
func Recover(ctx context.Context, s store.Store, privatePath, fingerprint string) (*Vault, error) {
	if len(fingerprint) != 64 {
		return nil, errors.New("the offline repository fingerprint is required")
	}
	id, err := readIdentity(privatePath, "private")
	if err != nil {
		return nil, err
	}
	defer clear(id.Key)
	priv, err := hpke.MLKEM1024().NewPrivateKey(id.Key)
	if err != nil {
		return nil, err
	}
	header, err := s.Get(ctx, recoveryKey)
	if err != nil {
		return nil, err
	}
	e, err := readEnvelope(header)
	if err != nil {
		return nil, err
	}
	master, err := hpke.Open(priv, hpke.HKDFSHA256(), hpke.AES256GCM(), info(e.ID), e.Cipher)
	if err != nil || len(master) != 32 {
		return nil, errors.New("cannot decrypt recovery envelope")
	}
	defer clear(master)
	v := createVault(master, e.ID, header)
	if !hmac.Equal([]byte(v.Fingerprint()), []byte(fingerprint)) {
		return nil, errors.New("recovery fingerprint mismatch")
	}
	return v, nil
}
