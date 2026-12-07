package update

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPublishedReleaseSignature(t *testing.T) {
	message, err := os.ReadFile(filepath.Join("testdata", "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	signature, err := os.ReadFile(filepath.Join("testdata", "SHA256SUMS.sig"))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifySignature(message, signature); err != nil {
		t.Fatal(err)
	}
	message[0] ^= 1
	if err := VerifySignature(message, signature); err == nil {
		t.Fatal("accepted changed release checksums")
	}
	message[0] ^= 1
	signature[len(signature)/2] ^= 1
	if err := VerifySignature(message, signature); err == nil {
		t.Fatal("accepted changed release signature")
	}
}
