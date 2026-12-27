package tlspolicy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func testCertificate(t *testing.T) tls.Certificate {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must.NoError(t, err)

	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	must.NoError(t, err)

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// tls12Suites are the only suites a TLS 1.2 client may negotiate.
var tls12Suites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305,
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
}

// handshake runs a real TLS handshake between a server on the policy and the
// given client, and reports what the client saw.
func handshake(t *testing.T, opts Options, clientConfig *tls.Config) (tls.ConnectionState, error) {
	t.Helper()

	serverConfig := ServerConfig(opts)
	serverConfig.Certificates = []tls.Certificate{testCertificate(t)}

	clientSide, serverSide := net.Pipe()
	t.Cleanup(func() {
		_ = clientSide.Close()
		_ = serverSide.Close()
	})

	server := tls.Server(serverSide, serverConfig)
	go func() {
		// The client's result is the one asserted on. Closing on failure is what
		// unblocks a client still waiting on the pipe.
		if err := server.HandshakeContext(t.Context()); err != nil {
			_ = serverSide.Close()
		}
	}()

	clientConfig.InsecureSkipVerify = true // the certificate is not what is under test
	client := tls.Client(clientSide, clientConfig)

	err := client.HandshakeContext(t.Context())

	return client.ConnectionState(), err
}

func TestServerConfig(T *testing.T) {
	T.Parallel()

	hybrids := []tls.CurveID{tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024}

	T.Run("defaults to TLS 1.3 and the hybrids with a classical fallback", func(t *testing.T) {
		t.Parallel()

		cfg := ServerConfig(Options{})

		test.EqOp(t, uint16(tls.VersionTLS13), cfg.MinVersion)
		test.SliceContainsAll(t, cfg.CurvePreferences, append([]tls.CurveID{tls.X25519, tls.CurveP256}, hybrids...))
		test.Nil(t, cfg.CipherSuites)
		test.Nil(t, cfg.Certificates)
	})

	T.Run("requiring post-quantum key exchange leaves only the hybrids", func(t *testing.T) {
		t.Parallel()

		cfg := ServerConfig(Options{RequirePostQuantumKeyExchange: true})

		test.EqOp(t, uint16(tls.VersionTLS13), cfg.MinVersion)
		test.SliceContainsAll(t, cfg.CurvePreferences, hybrids)
		test.Nil(t, cfg.CipherSuites)
	})

	T.Run("allowing TLS 1.2 lowers the floor and names its suites", func(t *testing.T) {
		t.Parallel()

		cfg := ServerConfig(Options{AllowTLS12: true})

		test.EqOp(t, uint16(tls.VersionTLS12), cfg.MinVersion)
		test.SliceContainsAll(t, cfg.CipherSuites, tls12Suites)
	})
}

func TestServerConfig_handshake(T *testing.T) {
	T.Parallel()

	T.Run("a default client gets a post-quantum key exchange", func(t *testing.T) {
		t.Parallel()

		// This is the regression test for the pinned curve list: the server
		// used to answer this same client with X25519.
		state, err := handshake(t, Options{}, &tls.Config{})

		must.NoError(t, err)
		test.EqOp(t, uint16(tls.VersionTLS13), state.Version)
		test.EqOp(t, tls.X25519MLKEM768, state.CurveID)
	})

	T.Run("a classical-only client still connects", func(t *testing.T) {
		t.Parallel()

		state, err := handshake(t, Options{}, &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}})

		must.NoError(t, err)
		test.EqOp(t, tls.X25519, state.CurveID)
	})

	T.Run("a TLS 1.2 client is refused", func(t *testing.T) {
		t.Parallel()

		_, err := handshake(t, Options{}, &tls.Config{MaxVersion: tls.VersionTLS12})

		test.Error(t, err)
	})

	T.Run("requiring post-quantum refuses a classical-only client", func(t *testing.T) {
		t.Parallel()

		_, err := handshake(t, Options{RequirePostQuantumKeyExchange: true},
			&tls.Config{CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256}})

		test.Error(t, err)
	})

	T.Run("requiring post-quantum admits a client with any one hybrid", func(t *testing.T) {
		t.Parallel()

		for _, curve := range []tls.CurveID{tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024} {
			state, err := handshake(t, Options{RequirePostQuantumKeyExchange: true},
				&tls.Config{CurvePreferences: []tls.CurveID{curve}})

			must.NoError(t, err)
			test.EqOp(t, curve, state.CurveID)
		}
	})

	T.Run("allowing TLS 1.2 admits a TLS 1.2 client on a listed suite", func(t *testing.T) {
		t.Parallel()

		state, err := handshake(t, Options{AllowTLS12: true}, &tls.Config{MaxVersion: tls.VersionTLS12})

		must.NoError(t, err)
		test.EqOp(t, uint16(tls.VersionTLS12), state.Version)
		test.SliceContains(t, tls12Suites, state.CipherSuite)
	})

	T.Run("allowing TLS 1.2 refuses a client with only an unlisted suite", func(t *testing.T) {
		t.Parallel()

		_, err := handshake(t, Options{AllowTLS12: true}, &tls.Config{
			MaxVersion:   tls.VersionTLS12,
			CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA},
		})

		test.Error(t, err)
	})

	T.Run("allowing TLS 1.2 still negotiates TLS 1.3 where the client can", func(t *testing.T) {
		t.Parallel()

		state, err := handshake(t, Options{AllowTLS12: true}, &tls.Config{})

		must.NoError(t, err)
		test.EqOp(t, uint16(tls.VersionTLS13), state.Version)
		test.EqOp(t, tls.X25519MLKEM768, state.CurveID)
	})
}
