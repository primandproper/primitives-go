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

// handshake runs a real TLS handshake between a server on the given policy and
// a client restricted to the given key exchanges, and reports what the client
// saw. A nil clientCurves leaves the client on crypto/tls's defaults.
func handshake(t *testing.T, requirePostQuantum bool, clientCurves []tls.CurveID, clientMaxVersion uint16) (tls.ConnectionState, error) {
	t.Helper()

	serverConfig := ServerConfig(requirePostQuantum)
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

	client := tls.Client(clientSide, &tls.Config{
		InsecureSkipVerify: true, // the certificate is not what is under test
		CurvePreferences:   clientCurves,
		MaxVersion:         clientMaxVersion,
	})

	err := client.HandshakeContext(t.Context())

	return client.ConnectionState(), err
}

func TestServerConfig(T *testing.T) {
	T.Parallel()

	T.Run("by default offers the hybrids with a classical fallback", func(t *testing.T) {
		t.Parallel()

		cfg := ServerConfig(false)

		test.EqOp(t, uint16(tls.VersionTLS12), cfg.MinVersion)
		test.SliceContainsAll(t, cfg.CurvePreferences, []tls.CurveID{
			tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024, tls.X25519, tls.CurveP256,
		})
		test.SliceNotEmpty(t, cfg.CipherSuites)
		test.Nil(t, cfg.Certificates)
	})

	T.Run("when required offers nothing without ML-KEM in it", func(t *testing.T) {
		t.Parallel()

		cfg := ServerConfig(true)

		test.EqOp(t, uint16(tls.VersionTLS13), cfg.MinVersion)
		test.SliceContainsAll(t, cfg.CurvePreferences, []tls.CurveID{
			tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024, tls.MLKEM1024,
		})
		test.SliceNotContains(t, cfg.CurvePreferences, tls.X25519)
		test.SliceNotContains(t, cfg.CurvePreferences, tls.CurveP256)
		test.SliceNotContains(t, cfg.CurvePreferences, tls.CurveP384)
		test.SliceNotContains(t, cfg.CurvePreferences, tls.CurveP521)
	})
}

func TestServerConfig_handshake(T *testing.T) {
	T.Parallel()

	T.Run("a default client gets a post-quantum key exchange by default", func(t *testing.T) {
		t.Parallel()

		// This is the regression test for the pinned curve list: the server
		// used to answer this same client with X25519.
		state, err := handshake(t, false, nil, 0)

		must.NoError(t, err)
		test.EqOp(t, tls.X25519MLKEM768, state.CurveID)
	})

	T.Run("a classical-only client still connects by default", func(t *testing.T) {
		t.Parallel()

		state, err := handshake(t, false, []tls.CurveID{tls.X25519}, 0)

		must.NoError(t, err)
		test.EqOp(t, tls.X25519, state.CurveID)
	})

	T.Run("a TLS 1.2 client still connects by default", func(t *testing.T) {
		t.Parallel()

		state, err := handshake(t, false, nil, tls.VersionTLS12)

		must.NoError(t, err)
		test.EqOp(t, uint16(tls.VersionTLS12), state.Version)
	})

	T.Run("when required a post-quantum client connects", func(t *testing.T) {
		t.Parallel()

		for _, curve := range []tls.CurveID{tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024, tls.MLKEM1024} {
			state, err := handshake(t, true, []tls.CurveID{curve}, 0)

			must.NoError(t, err, must.Sprintf("curve %s", curve))
			test.EqOp(t, curve, state.CurveID)
			test.EqOp(t, uint16(tls.VersionTLS13), state.Version)
		}
	})

	T.Run("when required a classical-only client is refused", func(t *testing.T) {
		t.Parallel()

		for _, curve := range []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384, tls.CurveP521} {
			_, err := handshake(t, true, []tls.CurveID{curve}, 0)

			test.Error(t, err, test.Sprintf("curve %s", curve))
		}
	})

	T.Run("when required a TLS 1.2 client is refused", func(t *testing.T) {
		t.Parallel()

		_, err := handshake(t, true, nil, tls.VersionTLS12)

		test.Error(t, err)
	})
}
