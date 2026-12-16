package vault

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"sovrel.local/sovrel/internal/store"
)

// CheckPublicKey verifies that a recovery public key belongs to an existing
// local binding. It does not need the local secret or repository credentials.
func CheckPublicKey(localPath, publicPath string) error {
	b, err := readBinding(localPath)
	if err != nil {
		return err
	}
	public, err := readIdentity(publicPath, "public")
	if err != nil {
		return err
	}
	digest := sha256.Sum256(public.Key)
	if !hmac.Equal(b.PublicDigest, digest[:]) {
		return errors.New("recovery public key does not match the existing vault")
	}
	return nil
}

// CheckRecoverySource verifies that the local binding, recovery identity and
// configured remote repository refer to the same existing repository.
func CheckRecoverySource(ctx context.Context, s store.Store, localPath, publicPath, fingerprint string) error {
	if err := CheckPublicKey(localPath, publicPath); err != nil {
		return err
	}
	b, err := readBinding(localPath)
	if err != nil {
		return err
	}
	if len(fingerprint) != 64 || !hmac.Equal([]byte(fingerprint), []byte(b.Fingerprint)) {
		return errors.New("recovery fingerprint does not match the existing vault")
	}
	header, err := s.Get(ctx, recoveryKey)
	if err != nil {
		return err
	}
	if !bytes.Equal(header, b.RepoEnvelope) {
		return errors.New("remote repository does not match the existing vault")
	}
	return nil
}

// RebindLocal recreates the local phrase binding using the offline recovery
// identity. The repository master key, envelope, fingerprint and snapshots
// are unchanged. The caller must install a private phrase file first.
func RebindLocal(ctx context.Context, s store.Store, localPath, secretPath, privatePath, publicPath, fingerprint string) (*Vault, error) {
	if err := distinct(localPath, secretPath, privatePath, publicPath); err != nil {
		return nil, err
	}
	if err := CheckRecoverySource(ctx, s, localPath, publicPath, fingerprint); err != nil {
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
	private, err := readIdentity(privatePath, "private")
	if err != nil {
		return nil, err
	}
	defer clear(private.Key)
	priv, err := hpke.MLKEM1024().NewPrivateKey(private.Key)
	if err != nil {
		return nil, errors.New("invalid recovery private key")
	}
	public, err := readIdentity(publicPath, "public")
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(priv.PublicKey().Bytes(), public.Key) {
		return nil, errors.New("recovery private and public keys do not match")
	}
	master, err := hpke.Open(priv, hpke.HKDFSHA256(), hpke.AES256GCM(), recoveryInfo(e.ID, e.Encryption), e.Cipher)
	legacyOff := false
	if err != nil && e.Encryption == EncryptionOff {
		master, err = hpke.Open(priv, hpke.HKDFSHA256(), hpke.AES256GCM(), info(e.ID), e.Cipher)
		legacyOff = err == nil
	}
	if err != nil || len(master) != 32 {
		return nil, errors.New("cannot decrypt the existing recovery envelope")
	}
	defer clear(master)
	cipher, _ := NormalizeEncryption(e.Encryption) // validated by readEnvelope
	v := createVaultCipher(master, e.ID, b.RepoEnvelope, cipher)
	if e.Encryption == "" || legacyOff {
		if err := verifyLegacyRecoveryMode(ctx, s, v); err != nil {
			return nil, errors.Join(ErrRecoveryMismatch, err)
		}
	}
	if !hmac.Equal([]byte(v.Fingerprint()), []byte(fingerprint)) {
		return nil, errors.New("recovered repository fingerprint mismatch")
	}
	phrase, err := readSecret(secretPath, true)
	if err != nil {
		return nil, err
	}
	defer clear(phrase)
	if err := ValidatePassphrase(phrase); err != nil {
		return nil, err
	}
	b.Mode = "passphrase"
	b.Salt = make([]byte, 16)
	if _, err := rand.Read(b.Salt); err != nil {
		return nil, err
	}
	k := localKEK(phrase, b.Salt)
	a, err := newAEAD(k)
	clear(k)
	if err != nil {
		return nil, err
	}
	b.Wrapped = a.Seal(nil, nil, master, info(e.ID))
	encoded, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	if err := replacePrivate(localPath, encoded); err != nil {
		return nil, err
	}
	converted, err := Load(localPath, secretPath)
	if err != nil || converted == nil || converted.Fingerprint() != fingerprint {
		return nil, errors.New("recovered local vault could not be verified")
	}
	return converted, nil
}
