package databasecfg

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"os"

	"github.com/primandproper/primitives-go/v3/errors"

	mysqldriver "github.com/go-sql-driver/mysql"
)

// The values ConnectionDetails.SSLMode accepts, weakest first. The names are
// libpq's, and they mean the same thing for MySQL.
const (
	// SSLModeDisable never encrypts. It is what local development against a
	// database without TLS sets.
	SSLModeDisable = "disable"
	// SSLModePrefer encrypts when the server offers it and falls back to
	// plaintext when it does not, so an attacker on the path can turn it off. It
	// never verifies the server's certificate.
	SSLModePrefer = "prefer"
	// SSLModeRequire refuses a plaintext connection but accepts any certificate,
	// so it stops eavesdropping and not impersonation. With SSLRootCert set it
	// behaves as SSLModeVerifyCA, as it does in libpq.
	SSLModeRequire = "require"
	// SSLModeVerifyCA requires TLS and a certificate signed by a trusted CA,
	// without checking that it was issued for the host being connected to.
	SSLModeVerifyCA = "verify-ca"
	// SSLModeVerifyFull requires TLS and a certificate signed by a trusted CA for
	// the host being connected to. It is the default.
	SSLModeVerifyFull = "verify-full"
)

// sslModes are every SSLMode there is.
var sslModes = []string{SSLModeDisable, SSLModePrefer, SSLModeRequire, SSLModeVerifyCA, SSLModeVerifyFull}

const (
	// sslRootCertSystem is the SSLRootCert value libpq and pgx read as "the
	// system's CA pool" rather than as a path. It implies SSLModeVerifyFull.
	sslRootCertSystem = "system"

	mysqlTLSConfigPrefix = "primitives-go-"

	// mysqlUnusableTLSConfig is never registered, so the driver refuses a DSN
	// that names it. It is how MySQLDSN, which has no error to return, fails
	// closed when the TLS settings cannot be honored.
	mysqlUnusableTLSConfig = mysqlTLSConfigPrefix + "unusable-tls-settings"
)

// mysqlTLSParam maps SSLMode and SSLRootCert onto the value of go-sql-driver's
// tls parameter, registering a TLS config with the driver for the combinations
// that have no built-in name.
func (x *ConnectionDetails) mysqlTLSParam() (string, error) {
	mode, rootCert := x.sslMode(), x.SSLRootCert

	// Both of these are what pgx does with the same settings.
	if rootCert == sslRootCertSystem {
		mode, rootCert = SSLModeVerifyFull, ""
	}
	if mode == SSLModeRequire && rootCert != "" {
		mode = SSLModeVerifyCA
	}

	switch mode {
	case SSLModeDisable:
		return "false", nil
	case SSLModePrefer:
		return "preferred", nil
	case SSLModeRequire:
		return "skip-verify", nil
	case SSLModeVerifyFull:
		if rootCert == "" {
			return "true", nil
		}
	case SSLModeVerifyCA:
	default:
		return "", errors.Newf("unknown sslMode %q", mode)
	}

	name := mysqlTLSConfigPrefix + mode
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}

	if rootCert != "" {
		pem, err := os.ReadFile(rootCert)
		if err != nil {
			return "", errors.Wrap(err, "reading sslRootCert")
		}

		tlsConfig.RootCAs = x509.NewCertPool()
		if !tlsConfig.RootCAs.AppendCertsFromPEM(pem) {
			return "", errors.Newf("sslRootCert %q holds no PEM certificate", rootCert)
		}

		// The driver's registry is global to the process. Naming the entry after
		// the certificate's contents means two connections share one only when
		// they would have registered the same thing.
		sum := sha256.Sum256(pem)
		name += "-" + hex.EncodeToString(sum[:])
	}

	if mode == SSLModeVerifyCA {
		skipHostnameVerification(tlsConfig)
	}

	if err := mysqldriver.RegisterTLSConfig(name, tlsConfig); err != nil {
		return "", errors.Wrap(err, "registering mysql TLS config")
	}

	return name, nil
}

// skipHostnameVerification makes cfg verify the server's chain but not its name.
// crypto/tls has no setting for that, so its own verification is turned off and
// the chain check done here instead.
func skipHostnameVerification(cfg *tls.Config) {
	roots := cfg.RootCAs

	cfg.InsecureSkipVerify = true
	cfg.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("server presented no certificate")
		}

		intermediates := x509.NewCertPool()
		for _, cert := range state.PeerCertificates[1:] {
			intermediates.AddCert(cert)
		}

		_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates})

		return err
	}
}
