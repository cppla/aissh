package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func TestStandaloneTLS(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	key, err := x509.MarshalPKCS8PrivateKey(priv)
	must(t, err)
	makeCert := func(end time.Time) tlsFiles {
		cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"ssh.example.org", "*.example.com"},
			NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: end}
		der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, priv)
		must(t, err)
		return tlsFiles{pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})}
	}
	valid := makeCert(time.Now().Add(time.Hour))
	const origin = "https://ssh.example.org:8443"
	for _, address := range []string{origin, "https://ssh.example.org", "https://ssh.example.com:8444", "https://shell.example.com:65535"} {
		cfg, err := directTLS(address, valid)
		if err != nil {
			t.Fatalf("directTLS(%q): %v", address, err)
		}
		if cfg.MinVersion < tls.VersionTLS12 || len(cfg.Certificates) != 1 {
			t.Fatal("unsafe TLS config")
		}
	}
	for _, bad := range []string{
		"", "http://ssh.example.org", "https://other.example.org", "https://ssh.example.org/path", "https://user@ssh.example.org",
		"https://ssh.example.org:", "https://ssh.example.org:0", "https://ssh.example.org:65536", "https://ssh.example.org#",
	} {
		if _, err = directTLS(bad, valid); err == nil {
			t.Errorf("invalid origin %q accepted", bad)
		}
	}
	_, other, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	otherKey, err := x509.MarshalPKCS8PrivateKey(other)
	must(t, err)
	mismatched := tlsFiles{valid.Certificate, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: otherKey})}
	for _, bad := range []tlsFiles{{}, {Certificate: valid.Certificate}, mismatched, makeCert(time.Now().Add(-time.Hour))} {
		if _, err = directTLS(origin, bad); err == nil {
			t.Error("invalid certificate accepted")
		}
	}
}
