package jetstream

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// writeCert writes a self-signed certificate and its key as PEM files in a
// temp dir and returns their paths. The same cert works as a CA and as a
// client cert, which is all the option builders check.
func writeCert(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

// apply runs the TLS config's options against a fresh nats.Options.
func apply(t *testing.T, cfg TLSConfig) (nats.Options, error) {
	t.Helper()
	var o nats.Options
	opts, err := cfg.options()
	if err != nil {
		return o, err
	}
	for _, opt := range opts {
		if err := opt(&o); err != nil {
			return o, err
		}
	}
	return o, nil
}

func TestTLSConfigEmptyAddsNothing(t *testing.T) {
	cfg := TLSConfig{}
	opts, err := cfg.options()
	if err != nil {
		t.Fatal(err)
	}
	if len(opts) != 0 || cfg.enabled() {
		t.Fatalf("empty config: got %d options, enabled=%v", len(opts), cfg.enabled())
	}
}

func TestTLSConfigCAOnly(t *testing.T) {
	ca, _ := writeCert(t)
	o, err := apply(t, TLSConfig{CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	if !o.Secure || o.RootCAsCB == nil || o.TLSCertCB != nil {
		t.Fatalf("CA only: Secure=%v RootCAsCB=%v TLSCertCB=%v", o.Secure, o.RootCAsCB != nil, o.TLSCertCB != nil)
	}
}

func TestTLSConfigMutualTLS(t *testing.T) {
	cert, key := writeCert(t)
	o, err := apply(t, TLSConfig{CAFile: cert, CertFile: cert, KeyFile: key, HandshakeFirst: true})
	if err != nil {
		t.Fatal(err)
	}
	if !o.Secure || o.RootCAsCB == nil || o.TLSCertCB == nil || !o.TLSHandshakeFirst {
		t.Fatalf("mTLS: Secure=%v RootCAsCB=%v TLSCertCB=%v HandshakeFirst=%v",
			o.Secure, o.RootCAsCB != nil, o.TLSCertCB != nil, o.TLSHandshakeFirst)
	}
}

func TestTLSConfigHalfPairRejected(t *testing.T) {
	cert, key := writeCert(t)
	for _, cfg := range []TLSConfig{{CertFile: cert}, {KeyFile: key}} {
		if _, err := cfg.options(); err == nil {
			t.Fatalf("%+v: expected error for cert without key or key without cert", cfg)
		}
	}
}

func TestTLSConfigMissingCAFileFails(t *testing.T) {
	if _, err := apply(t, TLSConfig{CAFile: filepath.Join(t.TempDir(), "missing.pem")}); err == nil {
		t.Fatal("expected error for missing CA file")
	}
}

func TestConnectRejectsHalfPair(t *testing.T) {
	c := New()
	c.Config.URL = "tls://127.0.0.1:1"
	c.Config.TLS = TLSConfig{CertFile: "client.crt"}
	if err := c.Connect(); err == nil {
		t.Fatal("expected Connect to fail on certFile without keyFile")
	}
}
