package fleet

import (
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"time"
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

// Enrollment sends the root as the last certificate. The invitation pins
// its exact DER hash. Verify the chain, name and EKU before sending any HTTP.
func Pinned(host, pin string) *tls.Config {
	c := TLS()
	c.ServerName = host
	c.InsecureSkipVerify = true // Fall back to neither a public CA nor trust on first use.
	c.VerifyConnection = func(s tls.ConnectionState) error {
		if err := Peer(s); err != nil {
			return err
		}
		if len(s.PeerCertificates) != 2 || Hash(s.PeerCertificates[1].Raw) != pin || !s.PeerCertificates[1].IsCA {
			return errors.New("unexpected Sovrel authority")
		}
		roots := x509.NewCertPool()
		roots.AddCert(s.PeerCertificates[1])
		_, err := s.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: roots, DNSName: host, CurrentTime: time.Now()})
		return err
	}
	return c
}
