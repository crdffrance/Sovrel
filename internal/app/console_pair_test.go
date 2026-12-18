package app

import (
	"bufio"
	"bytes"
	"crypto/mldsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"strings"
	"testing"
	"time"
)

func TestConsolePairInput(t *testing.T) {
	token := "A2345678901234567890123456"
	pin := strings.Repeat("AB", 32)
	body := "agent pair --server https://127.0.0.1:9444 --invite " + token + " --pin " + pin
	for _, prefix := range []string{"sovrel ", "sudo sovrel ", "sovrel.exe ", "sudo '/Library/Application Support/Sovrel-System/bin/sovrel' "} {
		for _, mode := range []string{"", "--manage", "--monitor"} {
			var flags []string
			if mode != "" {
				flags = []string{mode}
			}
			var out bytes.Buffer
			var a connection
			in := strings.NewReader(prefix + body + "\nyes\n")
			reader := bufio.NewReader(in)
			got, err := pairingInput(&a, flags, reader, in, &out)
			if err != nil || got != token || a.Pin != strings.ToLower(pin) || a.ObserveOnly != (mode == "--monitor") || a.askFolders != (mode == "--manage") || strings.Contains(out.String(), token) {
				t.Fatalf("unexpected pairing input: %v", err)
			}
			if answer, _ := reader.ReadString('\n'); answer != "yes\n" {
				t.Fatal("plan confirmation lost")
			}
		}
	}
	for _, line := range []string{"sovrel " + body + " --manage", "sovrel " + body + "; exit", "sovrel " + body + " 2>/dev/null", "other " + body, "sovrel " + strings.Replace(body, "https:", "http:", 1), "sovrel " + strings.Replace(body, "127.0.0.1", "user@localhost", 1), "sovrel " + strings.Replace(body, "9444", "9445", 1), "sovrel " + strings.Replace(body, pin, strings.Repeat("ZZ", 32), 1), "sovrel " + strings.Replace(body, "127.0.0.1", "", 1), "sovrel " + strings.Replace(body, "127.0.0.1", "host;echo", 1)} {
		var a connection
		var out bytes.Buffer
		in := strings.NewReader(line + "\n")
		if _, err := pairingInput(&a, nil, bufio.NewReader(in), in, &out); err == nil || strings.Contains(out.String()+err.Error(), token) {
			t.Fatal("invalid invitation accepted or echoed")
		}
	}
}
func TestConsoleClientIdentity(t *testing.T) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := x509.Certificate{PublicKey: key.Public(), Subject: pkix.Name{CommonName: "device"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, SignatureAlgorithm: x509.MLDSA65}
	if !validClientIdentity(&cert, "device", key, now) || validClientIdentity(&cert, "other", key, now) || validClientIdentity(&cert, "device", key, cert.NotAfter) || validClientIdentity(&cert, "device", key, now.Add(-2*time.Hour)) {
		t.Fatal("identity or validity check")
	}
	cert.ExtKeyUsage[0] = x509.ExtKeyUsageServerAuth
	if validClientIdentity(&cert, "device", key, now) {
		t.Fatal("accepted a server certificate")
	}
}
