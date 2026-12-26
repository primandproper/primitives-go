package databasecfg

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// testCA is a certificate authority of a test's own, written to disk as the
// file an SSLRootCert names.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	path string
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "databasecfg test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	must.NoError(t, err)

	cert, err := x509.ParseCertificate(der)
	must.NoError(t, err)

	path := filepath.Join(t.TempDir(), "ca.pem")
	must.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))

	return &testCA{cert: cert, key: key, path: path}
}

// issue returns a PEM server certificate and key for host, which may be an IP.
func (ca *testCA) issue(t *testing.T, host string) (certPEM, keyPEM []byte) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "databasecfg test server"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}

	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	must.NoError(t, err)

	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	must.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

func mysqlDetails(mode, rootCert string) *ConnectionDetails {
	return &ConnectionDetails{
		Username:    "admin",
		Password:    "secret",
		Database:    "mydb",
		Host:        "dbhost",
		Port:        3306,
		SSLMode:     mode,
		SSLRootCert: rootCert,
	}
}

// handshake runs a TLS handshake between the client config the driver resolved
// from a DSN and a server presenting ca's certificate for host.
func handshake(t *testing.T, client *tls.Config, ca *testCA, host string) error {
	t.Helper()

	certPEM, keyPEM := ca.issue(t, host)
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	must.NoError(t, err)

	// A real socket rather than net.Pipe: a client rejecting the certificate
	// writes its alert while the server is still writing its flight, and with no
	// buffer between them both would wait forever.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	must.NoError(t, err)
	defer func() { _ = listener.Close() }()

	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		_ = tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}}).HandshakeContext(t.Context())
	}()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	must.NoError(t, err)
	defer func() { _ = conn.Close() }()

	return tls.Client(conn, client).HandshakeContext(t.Context())
}

func TestConnectionDetails_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("defaults to verify-full", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, SSLModeVerifyFull, ConnectionDetails{}.WithDefaults().SSLMode)
		test.StrContains(t, (&ConnectionDetails{}).PostgresDSN(), "sslmode=verify-full")
	})

	T.Run("keeps a mode that was set", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, SSLModeDisable, ConnectionDetails{SSLMode: SSLModeDisable}.WithDefaults().SSLMode)
	})
}

func TestConnectionDetails_ValidateWithContext_SSLMode(T *testing.T) {
	T.Parallel()

	for _, mode := range append([]string{""}, sslModes...) {
		T.Run("accepts "+mode, func(t *testing.T) {
			t.Parallel()

			test.NoError(t, mysqlDetails(mode, "").ValidateWithContext(t.Context()))
		})
	}

	for _, mode := range []string{"allow", "VERIFY-FULL", "false", "bogus"} {
		T.Run("rejects "+mode, func(t *testing.T) {
			t.Parallel()

			test.ErrorContains(t, mysqlDetails(mode, "").ValidateWithContext(t.Context()), "must be one of")
		})
	}

	T.Run("a defaulted config with no write connection still validates", func(t *testing.T) {
		t.Parallel()

		cfg := Config{ReadConnection: *mysqlDetails("", "")}.WithDefaults()
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("sqlite ignores the mode", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:       ProviderSQLite,
			ReadConnection: ConnectionDetails{Database: "/tmp/test.db", SSLMode: "bogus", SSLRootCert: "/ca.pem"},
		}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
		test.EqOp(t, "/tmp/test.db", cfg.GetReadConnectionString())
	})
}

func TestConnectionDetails_MySQLDSN_TLS(T *testing.T) {
	T.Parallel()

	ca, otherCA := newTestCA(T), newTestCA(T)

	for _, tc := range []struct {
		mode, rootCert, expected string
	}{
		{mode: "", expected: "true"},
		{mode: SSLModeDisable, expected: "false"},
		{mode: SSLModePrefer, expected: "preferred"},
		{mode: SSLModeRequire, expected: "skip-verify"},
		{mode: SSLModeVerifyCA, expected: "primitives-go-verify-ca"},
		{mode: SSLModeVerifyFull, expected: "true"},
		{mode: SSLModeRequire, rootCert: "system", expected: "true"},
	} {
		T.Run("mode "+tc.mode+" root cert "+tc.rootCert, func(t *testing.T) {
			t.Parallel()

			dsn := mysqlDetails(tc.mode, tc.rootCert).MySQLDSN()
			test.StrHasSuffix(t, "&tls="+tc.expected, dsn)

			_, err := mysqldriver.ParseDSN(dsn)
			test.NoError(t, err)
		})
	}

	for _, tc := range []struct {
		signer   *testCA
		name     string
		mode     string
		certHost string
		connects bool
	}{
		{name: "verify-full, right CA and host", mode: SSLModeVerifyFull, signer: ca, certHost: "dbhost", connects: true},
		{name: "verify-full, wrong host", mode: SSLModeVerifyFull, signer: ca, certHost: "elsewhere"},
		{name: "verify-full, wrong CA", mode: SSLModeVerifyFull, signer: otherCA, certHost: "dbhost"},
		{name: "verify-ca, wrong host", mode: SSLModeVerifyCA, signer: ca, certHost: "elsewhere", connects: true},
		{name: "verify-ca, wrong CA", mode: SSLModeVerifyCA, signer: otherCA, certHost: "dbhost"},
		{name: "require with a root cert, wrong CA", mode: SSLModeRequire, signer: otherCA, certHost: "dbhost"},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			parsed, err := mysqldriver.ParseDSN(mysqlDetails(tc.mode, ca.path).MySQLDSN())
			must.NoError(t, err)
			must.NotNil(t, parsed.TLS)

			err = handshake(t, parsed.TLS, tc.signer, tc.certHost)
			if tc.connects {
				test.NoError(t, err)
			} else {
				test.Error(t, err)
			}
		})
	}

	T.Run("verify-ca without a root cert does not trust an unknown CA", func(t *testing.T) {
		t.Parallel()

		parsed, err := mysqldriver.ParseDSN(mysqlDetails(SSLModeVerifyCA, "").MySQLDSN())
		must.NoError(t, err)
		test.Error(t, handshake(t, parsed.TLS, ca, "dbhost"))
	})

	notPEM := filepath.Join(T.TempDir(), "not.pem")
	must.NoError(T, os.WriteFile(notPEM, []byte("nope"), 0o600))

	for name, details := range map[string]*ConnectionDetails{
		"missing root cert": mysqlDetails(SSLModeVerifyFull, "/nonexistent/ca.pem"),
		"root cert not PEM": mysqlDetails(SSLModeVerifyFull, notPEM),
		// The driver reads a bare tls=false as plaintext, so an unknown mode must
		// never be passed through.
		"unknown mode": mysqlDetails("false", ""),
	} {
		T.Run("the driver refuses "+name, func(t *testing.T) {
			t.Parallel()

			_, err := mysqldriver.ParseDSN(details.MySQLDSN())
			test.ErrorContains(t, err, mysqlUnusableTLSConfig)
		})
	}

	T.Run("NewDatabase reports an unreadable root cert", func(t *testing.T) {
		t.Parallel()

		good, bad := *mysqlDetails("", ""), *mysqlDetails("", "/nonexistent/ca.pem")

		client, err := NewDatabase(t.Context(), &Config{Provider: ProviderMySQL, ReadConnection: bad}, nil)
		test.Nil(t, client)
		test.ErrorIs(t, err, os.ErrNotExist)

		client, err = NewDatabase(t.Context(), &Config{Provider: ProviderMySQL, ReadConnection: good, WriteConnection: bad}, nil)
		test.Nil(t, client)
		test.ErrorIs(t, err, os.ErrNotExist)
	})
}
