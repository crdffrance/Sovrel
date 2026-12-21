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

	"golang.org/x/crypto/chacha20poly1305"
)

// Encrypted objects use a fresh per-object key. A 256-bit salt separates
// messages even across concurrent machines and restores.
// Version 1 domain separators are fixed bytes so existing archives stay readable.
const objectMagic = "\x72\x75\x73\x74\x69\x63\x01"
const plainMagic = "sovrel\x02"
const xchachaMagic = "sovrel\x03"
const v1KDFPrefix = "\x72\x75\x73\x74\x69\x63/v1/"
const saltSize = 32

const (
	EncryptionAES     = "aes-256-gcm"
	EncryptionXChaCha = "xchacha20-poly1305"
	EncryptionOff     = "off"
)

type Vault struct {
	objectKey    []byte
	idKey        []byte
	fingerprint  string
	headerDigest [32]byte
	cipher       string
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
	cipher := EncryptionOff
	if encrypted {
		cipher = EncryptionAES
	}
	return createVaultCipher(master, id, header, cipher)
}

func createVaultCipher(master, id []byte, header []byte, cipher string) *Vault {
	return &Vault{
		objectKey: derive(master, id, "objects"), idKey: derive(master, id, "ids"),
		fingerprint:  hex.EncodeToString(derive(master, id, "repository-pin")),
		headerDigest: sha256.Sum256(header),
		cipher:       cipher,
	}
}

func (v *Vault) Fingerprint() string { return v.fingerprint }

func NormalizeEncryption(mode string) (string, error) {
	switch mode {
	case "", "on", "aes-256", EncryptionAES:
		return EncryptionAES, nil
	case "xchacha20", EncryptionXChaCha:
		return EncryptionXChaCha, nil
	case EncryptionOff:
		return mode, nil
	default:
		return "", errors.New("encryption must be aes-256-gcm, xchacha20-poly1305 or off")
	}
}

func (v *Vault) Encryption() string { return v.cipher }

// SQLStagingKey protects a local capture independently of the repository cipher.
func (v *Vault) SQLStagingKey(scope string) []byte {
	return derive(v.objectKey, nil, "local/sql-staging-v1/"+scope)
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

// BatchID returns a sequential ID function for one domain. Each call
// starts a separate HMAC, with the same label and key as ID. Keep the
// function local to one batch and one goroutine.
func (v *Vault) BatchID(domain string) func([]byte) string {
	mac := hmac.New(sha256.New, v.idKey)
	label := sha256.Sum256([]byte(domain))
	var digest [sha256.Size]byte
	return func(b []byte) string {
		mac.Reset()
		mac.Write(label[:])
		mac.Write(b)
		var id [sha256.Size * 2]byte
		hex.Encode(id[:], mac.Sum(digest[:0]))
		return string(id[:])
	}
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
	if v.cipher == EncryptionOff {
		label := sha256.Sum256([]byte(domain))
		mac := hmac.New(sha256.New, v.objectKey)
		mac.Write(label[:])
		mac.Write(b)
		out := append([]byte(plainMagic), mac.Sum(nil)...)
		return append(out, b...), nil
	}
	if v.cipher == EncryptionXChaCha {
		header := make([]byte, len(xchachaMagic)+saltSize+chacha20poly1305.NonceSizeX)
		copy(header, xchachaMagic)
		salt := header[len(xchachaMagic) : len(xchachaMagic)+saltSize]
		nonce := header[len(xchachaMagic)+saltSize:]
		if _, err := rand.Read(header[len(xchachaMagic):]); err != nil {
			return nil, err
		}
		key := derive(v.objectKey, salt, "object/"+domain)
		defer clear(key)
		aead, err := chacha20poly1305.NewX(key)
		if err != nil {
			return nil, err
		}
		return aead.Seal(header, nonce, b, header), nil
	}
	if v.cipher != EncryptionAES {
		return nil, errors.New("unsupported object cipher")
	}
	header := make([]byte, len(objectMagic)+saltSize)
	copy(header, objectMagic)
	salt := header[len(objectMagic):]
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	key := derive(v.objectKey, salt, "object/"+domain)
	defer clear(key)
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	return aead.Seal(header, nil, b, header), nil
}

func (v *Vault) Open(domain string, b []byte) ([]byte, error) {
	if v.cipher == EncryptionOff {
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
	if v.cipher == EncryptionXChaCha {
		n := len(xchachaMagic) + saltSize + chacha20poly1305.NonceSizeX
		if domain == "" || strings.ContainsRune(domain, 0) || len(b) < n+chacha20poly1305.Overhead || !bytes.Equal(b[:len(xchachaMagic)], []byte(xchachaMagic)) {
			return nil, errors.New("invalid XChaCha20-Poly1305 object")
		}
		key := derive(v.objectKey, b[len(xchachaMagic):len(xchachaMagic)+saltSize], "object/"+domain)
		defer clear(key)
		aead, err := chacha20poly1305.NewX(key)
		if err != nil {
			return nil, err
		}
		return aead.Open(nil, b[len(xchachaMagic)+saltSize:n], b[n:], b[:n])
	}
	if v.cipher != EncryptionAES {
		return nil, errors.New("unsupported object cipher")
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
