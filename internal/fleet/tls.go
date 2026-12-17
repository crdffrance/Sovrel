package fleet

import (
	"context"
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"sync/atomic"
)

func TLS() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}, SessionTicketsDisabled: true}
}

func Peer(s tls.ConnectionState) error {
	if s.Version != tls.VersionTLS13 || s.CurveID != tls.X25519MLKEM768 || len(s.PeerCertificates) == 0 {
		return errors.New("PQC required")
	}
	leaf := s.PeerCertificates[0]
	k, ok := leaf.PublicKey.(*mldsa.PublicKey)
	if !ok || k.Parameters() != mldsa.MLDSA65() || leaf.SignatureAlgorithm != x509.MLDSA65 {
		return errors.New("ML-DSA-65 required")
	}
	return nil
}

// The console includes its private CA in the TLS chain. The invitation
// carries its SHA-256 digest, not a PEM blob. Bootstrap with no trusted
// roots, client identity or HTTP request. Only the exact pinned CA can be
// used to establish a second, normally verified TLS connection.
var cachedAuthority atomic.Pointer[x509.Certificate]

func pinnedAuthority(ctx context.Context, address, host, pin string) (*x509.Certificate, error) {
	if cached := cachedAuthority.Load(); cached != nil && Hash(cached.Raw) == pin {
		return cached, nil
	}
	probe := TLS()
	probe.ServerName = host
	probe.RootCAs = x509.NewCertPool()
	dialer := tls.Dialer{Config: probe}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err == nil {
		conn.Close()
		return nil, errors.New("unexpected successful TLS connection with empty trust store")
	}
	var rejected *tls.CertificateVerificationError
	if !errors.As(err, &rejected) {
		return nil, err
	}
	chain := rejected.UnverifiedCertificates
	if len(chain) != 2 || !chain[1].IsCA || Hash(chain[1].Raw) != pin {
		return nil, errors.New("unexpected Sovrel authority")
	}
	cachedAuthority.Store(chain[1])
	return chain[1], nil
}

func Pinned(ctx context.Context, address, pin string) (*tls.Config, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil || host == "" || len(pin) != 64 {
		return nil, errors.New("invalid console address or fingerprint")
	}
	root, err := pinnedAuthority(ctx, address, host, pin)
	if err != nil {
		return nil, err
	}
	c := TLS()
	c.ServerName = host
	c.RootCAs = x509.NewCertPool()
	c.RootCAs.AddCert(root)
	c.VerifyConnection = func(s tls.ConnectionState) error {
		if err := Peer(s); err != nil {
			return err
		}
		if len(s.PeerCertificates) != 2 || Hash(s.PeerCertificates[1].Raw) != pin || len(s.VerifiedChains) == 0 {
			return errors.New("unexpected Sovrel authority")
		}
		return nil
	}
	return c, nil
}
