// Package vault implements the versioned cryptography of a sovrel repository.
package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

// Each envelope is an AES-GCM message under a fresh per-message key. The 256-bit
// salt separates messages even across concurrent machines and restores.
// Version 1 domain separators are fixed bytes so existing archives stay readable.
const objectMagic = "\x72\x75\x73\x74\x69\x63\x01"
const plainMagic = "sovrel\x02"
const v1KDFPrefix = "\x72\x75\x73\x74\x69\x63/v1/"
const saltSize = 32

type Vault struct {
	objectKey    []byte
	idKey        []byte
	fingerprint  string
	headerDigest [32]byte
	encrypted    bool
}

func derive(secret, salt []byte, info string) []byte {
	k, err := hkdf.Key(sha256.New, secret, salt, v1KDFPrefix+info, 32)
	if err != nil {
		panic(err)
	} // SHA-256 with 32 bytes always meets the HKDF length bound.
	return k
}
func createVault(master, id []byte, header []byte) *Vault {
	return createVaultMode(master, id, header, true)
}

func createVaultMode(master, id []byte, header []byte, encrypted bool) *Vault {
	return &Vault{
		objectKey: derive(master, id, "objects"), idKey: derive(master, id, "ids"),
		fingerprint:  hex.EncodeToString(derive(master, id, "repository-pin")),
		headerDigest: sha256.Sum256(header),
		encrypted:    encrypted,
	}
}

func (v *Vault) Fingerprint() string { return v.fingerprint }
func (v *Vault) Encryption() string {
	if v.encrypted {
		return "on"
	}
	return "off"
}

// ID detects duplicates only within a repository and its supplied domain.
func (v *Vault) ID(domain string, b []byte) string {
	m := hmac.New(sha256.New, v.idKey)
	// Hash the label to a fixed-size field before the variable-length payload.
	label := sha256.Sum256([]byte(domain))
	m.Write(label[:])
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil))
}

func newAEAD(secret []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (v *Vault) Seal(domain string, b []byte) ([]byte, error) {
	if domain == "" || strings.ContainsRune(domain, 0) {
		return nil, errors.New("invalid encryption domain")
	}
	if !v.encrypted {
		label := sha256.Sum256([]byte(domain))
		mac := hmac.New(sha256.New, v.objectKey)
		mac.Write(label[:])
		mac.Write(b)
		out := append([]byte(plainMagic), mac.Sum(nil)...)
		return append(out, b...), nil
	}
	header := make([]byte, len(objectMagic)+saltSize)
	copy(header, objectMagic)
	salt := header[len(objectMagic):]
	rand.Read(salt)
	key := derive(v.objectKey, salt, "object/"+domain)
	defer clear(key)
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	return aead.Seal(header, nil, b, header), nil
}

func (v *Vault) Open(domain string, b []byte) ([]byte, error) {
	if !v.encrypted {
		n := len(plainMagic) + sha256.Size
		if domain == "" || strings.ContainsRune(domain, 0) || len(b) < n || !bytes.Equal(b[:len(plainMagic)], []byte(plainMagic)) {
			return nil, errors.New("invalid unencrypted object")
		}
		label := sha256.Sum256([]byte(domain))
		mac := hmac.New(sha256.New, v.objectKey)
		mac.Write(label[:])
		mac.Write(b[n:])
		if !hmac.Equal(b[len(plainMagic):n], mac.Sum(nil)) {
			return nil, errors.New("unencrypted object failed integrity verification")
		}
		return append([]byte(nil), b[n:]...), nil
	}
	n := len(objectMagic) + saltSize
	if domain == "" || strings.ContainsRune(domain, 0) || len(b) < n || !bytes.Equal(b[:len(objectMagic)], []byte(objectMagic)) {
		return nil, errors.New("invalid encrypted object")
	}
	key := derive(v.objectKey, b[len(objectMagic):n], "object/"+domain)
	defer clear(key)
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	return aead.Open(nil, nil, b[n:], b[:n])
}
