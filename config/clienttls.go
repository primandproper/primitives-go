package config

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"os"

	"github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// ClientTLS says whether, and how, a client in this module encrypts its
// connection to a server. The Redis and Kafka providers' configs each hold one.
//
// The zero value is no TLS. Enabled alone is what a server with a certificate
// from a public CA needs: the certificate is verified against the system's CA
// pool, for the host being connected to.
type ClientTLS struct {
	// CAFile is a PEM file of the CA certificates to trust, in place of the
	// system's. It is read when the client is built.
	CAFile string `env:"CA_FILE" json:"caFile,omitempty" yaml:"caFile,omitempty"`
	// ServerName is the name the server's certificate must be issued for. Unset,
	// it is the host being connected to. Set it when the server is reached
	// through an address its certificate does not name.
	ServerName string `env:"SERVER_NAME" json:"serverName,omitempty" yaml:"serverName,omitempty"`
	// Enabled turns TLS on. The other fields are an error without it, so that a
	// config which names a CA cannot connect in the clear.
	Enabled bool `env:"ENABLED" json:"enabled,omitempty" yaml:"enabled,omitempty"`
	// InsecureSkipVerify encrypts the connection and accepts any certificate, so
	// it stops eavesdropping and not impersonation. It is an error alongside
	// CAFile, which it would ignore.
	InsecureSkipVerify bool `env:"INSECURE_SKIP_VERIFY" json:"insecureSkipVerify,omitempty" yaml:"insecureSkipVerify,omitempty"`
}

var _ validation.ValidatableWithContext = (*ClientTLS)(nil)

// ValidateWithContext checks the fields against each other. It does not read
// CAFile, which may not exist where a config is validated.
func (c *ClientTLS) ValidateWithContext(context.Context) error {
	return c.check()
}

func (c *ClientTLS) check() error {
	if !c.Enabled && *c != (ClientTLS{}) {
		return errors.New("TLS settings are given, but TLS is not enabled")
	}

	if c.InsecureSkipVerify && c.CAFile != "" {
		return errors.New("a CA file and insecureSkipVerify contradict each other")
	}

	return nil
}

// Build returns the crypto/tls configuration c describes, or nil when TLS is
// not enabled. It validates c first.
func (c *ClientTLS) Build() (*tls.Config, error) {
	if err := c.check(); err != nil {
		return nil, errors.Wrap(err, "validating TLS config")
	}

	if !c.Enabled {
		return nil, nil //nolint:nilnil // a nil *tls.Config is how every client spells "no TLS"
	}

	built := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         c.ServerName,
		InsecureSkipVerify: c.InsecureSkipVerify, //nolint:gosec // gated on the explicit InsecureSkipVerify config flag
	}

	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, errors.Wrap(err, "reading TLS CA file")
		}

		built.RootCAs = x509.NewCertPool()
		if !built.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.Newf("TLS CA file %q holds no PEM certificate", c.CAFile)
		}
	}

	return built, nil
}
