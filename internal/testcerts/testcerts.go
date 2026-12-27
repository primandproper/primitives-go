// Package testcerts makes the certificates that tests of this module's TLS
// clients serve with.
package testcerts

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shoenig/test/must"
)

// Bundle is a server certificate and the CA that signed it.
type Bundle struct {
	// CAFile is the path of the CA's certificate, for a client to trust.
	CAFile string
	// Certificate and Key are the server's, PEM encoded. The key is PKCS #8.
	Certificate []byte
	Key         []byte
}

// New makes a CA and a certificate signed by it for localhost and 127.0.0.1.
func New(tb testing.TB) *Bundle {
	tb.Helper()

	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "primitives-go test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must.NoError(tb, err)

	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	must.NoError(tb, err)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must.NoError(tb, err)

	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    ca.NotBefore,
		NotAfter:     ca.NotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}, ca, &key.PublicKey, caKey)
	must.NoError(tb, err)

	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	must.NoError(tb, err)

	caFile := filepath.Join(tb.TempDir(), "ca.crt")
	must.NoError(tb, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600))

	return &Bundle{
		CAFile:      caFile,
		Certificate: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		Key:         pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	}
}
