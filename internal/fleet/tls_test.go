package fleet

import (
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPinnedTLSRequiresVerifiedChainAndHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	rootKey, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test authority"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, rootKey.Public(), rootKey)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pin := Hash(der)
	var requests atomic.Int32
	serve := func(ip string) *httptest.Server {
		leaf := &x509.Certificate{SerialNumber: big.NewInt(2), IPAddresses: []net.IP{net.ParseIP(ip)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
		cert, err := x509.CreateCertificate(rand.Reader, leaf, root, leafKey.Public(), rootKey)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(204) }))
		srv.Config.ErrorLog = log.New(io.Discard, "", 0)
		srv.TLS = TLS()
		srv.TLS.Certificates = []tls.Certificate{{Certificate: [][]byte{cert, der}, PrivateKey: leafKey}}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv
	}
	server := serve("127.0.0.1")
	addr := server.Listener.Addr().String()
	if _, err := Pinned(ctx, addr, strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted wrong pin")
	}
	check := func(s *httptest.Server) error {
		cfg, err := Pinned(ctx, s.Listener.Addr().String(), pin)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.InsecureSkipVerify || cfg.RootCAs == nil || cfg.ServerName != "127.0.0.1" {
			t.Fatal("native verification disabled")
		}
		client := http.Client{Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}}
		req, err := http.NewRequestWithContext(ctx, "GET", s.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if len(resp.TLS.VerifiedChains) == 0 {
			t.Fatal("no verified chain")
		}
		return nil
	}
	if err := check(server); err != nil {
		t.Fatal(err)
	}
	if err := check(serve("192.0.2.1")); err == nil {
		t.Fatal("accepted wrong server identity")
	}
	if _, err := Pinned(ctx, addr, strings.Repeat("0", 64)); err == nil {
		t.Fatal("cached authority bypassed pin")
	}
	if n := requests.Load(); n != 1 {
		t.Fatalf("expected one authenticated request, got %d", n)
	}
}
