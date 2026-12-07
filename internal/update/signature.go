// Package update verifies signed Sovrel releases before changing an executable.
package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
)

// This key is also pinned by the Debian bootstrap and published in packaging.
const releasePublicKey = "AAAAC3NzaC1lZDI1NTE5AAAAIAOjsaV0ZCt0YJ2SPoXvaIjDKwIdUE7xQDOWlNV4qmvo"

type wireReader struct{ data []byte }

func (r *wireReader) string() ([]byte, error) {
	if len(r.data) < 4 {
		return nil, errors.New("truncated SSH signature")
	}
	size := binary.BigEndian.Uint32(r.data[:4])
	r.data = r.data[4:]
	if uint64(size) > uint64(len(r.data)) {
		return nil, errors.New("invalid SSH signature length")
	}
	value := r.data[:size]
	r.data = r.data[size:]
	return value, nil
}

func appendString(dst, value []byte) []byte {
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(value)))
	dst = append(dst, size[:]...)
	return append(dst, value...)
}

// VerifySignature checks OpenSSH's detached SSHSIG format, the pinned Ed25519
// key, its file namespace, and the SHA-512 message digest used by the release.
func VerifySignature(message, armored []byte) error {
	if len(armored) == 0 || len(armored) > 8192 || !bytes.HasPrefix(armored, []byte("-----BEGIN SSH SIGNATURE-----")) {
		return errors.New("invalid release signature armor")
	}
	block, rest := pem.Decode(armored)
	if block == nil || block.Type != "SSH SIGNATURE" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return errors.New("invalid release signature armor")
	}
	if len(block.Bytes) < 10 || !bytes.Equal(block.Bytes[:6], []byte("SSHSIG")) || binary.BigEndian.Uint32(block.Bytes[6:10]) != 1 {
		return errors.New("unsupported release signature")
	}
	r := wireReader{block.Bytes[10:]}
	key, err := r.string()
	if err != nil {
		return err
	}
	pinned, err := base64.StdEncoding.DecodeString(releasePublicKey)
	if err != nil || !bytes.Equal(key, pinned) {
		return errors.New("release signature used an unknown key")
	}
	namespace, err := r.string()
	if err != nil || !bytes.Equal(namespace, []byte("file")) {
		return errors.New("invalid release signature namespace")
	}
	reserved, err := r.string()
	if err != nil || len(reserved) != 0 {
		return errors.New("invalid release signature options")
	}
	hashName, err := r.string()
	if err != nil || !bytes.Equal(hashName, []byte("sha512")) {
		return errors.New("invalid release signature hash")
	}
	signatureWire, err := r.string()
	if err != nil || len(r.data) != 0 {
		return errors.New("invalid release signature data")
	}
	sig := wireReader{signatureWire}
	algorithm, err := sig.string()
	if err != nil || !bytes.Equal(algorithm, []byte("ssh-ed25519")) {
		return errors.New("invalid release signature algorithm")
	}
	bytesSignature, err := sig.string()
	if err != nil || len(sig.data) != 0 || len(bytesSignature) != ed25519.SignatureSize {
		return errors.New("invalid release signature bytes")
	}
	pub := wireReader{pinned}
	keyAlgorithm, err := pub.string()
	if err != nil || !bytes.Equal(keyAlgorithm, []byte("ssh-ed25519")) {
		return errors.New("invalid pinned release key")
	}
	publicBytes, err := pub.string()
	if err != nil || len(pub.data) != 0 || len(publicBytes) != ed25519.PublicKeySize {
		return errors.New("invalid pinned release key")
	}
	digest := sha512.Sum512(message)
	signed := append([]byte("SSHSIG"), appendString(nil, namespace)...)
	signed = appendString(signed, reserved)
	signed = appendString(signed, hashName)
	signed = appendString(signed, digest[:])
	if !ed25519.Verify(ed25519.PublicKey(publicBytes), signed, bytesSignature) {
		return errors.New("release signature verification failed")
	}
	return nil
}
