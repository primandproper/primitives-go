package config_test

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"testing"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/internal/testcerts"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestClientTLS_ValidateWithContext(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		cfg   config.ClientTLS
		valid bool
	}{
		"zero value":                      {valid: true},
		"enabled":                         {cfg: config.ClientTLS{Enabled: true}, valid: true},
		"enabled with a CA and a name":    {cfg: config.ClientTLS{Enabled: true, CAFile: "ca.pem", ServerName: "x"}, valid: true},
		"enabled without verification":    {cfg: config.ClientTLS{Enabled: true, InsecureSkipVerify: true}, valid: true},
		"CA without enabled":              {cfg: config.ClientTLS{CAFile: "ca.pem"}},
		"server name without enabled":     {cfg: config.ClientTLS{ServerName: "x"}},
		"skipping verify without enabled": {cfg: config.ClientTLS{InsecureSkipVerify: true}},
		"CA that would be ignored":        {cfg: config.ClientTLS{Enabled: true, CAFile: "ca.pem", InsecureSkipVerify: true}},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			err := tc.cfg.ValidateWithContext(t.Context())
			if tc.valid {
				test.NoError(t, err)
			} else {
				test.Error(t, err)
			}
		})
	}
}

func TestClientTLS_Build(T *testing.T) {
	T.Parallel()

	T.Run("is nil when TLS is off", func(t *testing.T) {
		t.Parallel()

		built, err := new(config.ClientTLS{}).Build()
		must.NoError(t, err)
		test.Nil(t, built)
	})

	T.Run("verifies against the system's CAs by default", func(t *testing.T) {
		t.Parallel()

		built, err := new(config.ClientTLS{Enabled: true}).Build()
		must.NoError(t, err)
		must.NotNil(t, built)
		test.False(t, built.InsecureSkipVerify)
		test.Nil(t, built.RootCAs)
		test.EqOp(t, uint16(tls.VersionTLS12), built.MinVersion)
	})

	T.Run("carries every setting", func(t *testing.T) {
		t.Parallel()

		built, err := new(config.ClientTLS{Enabled: true, ServerName: "x", CAFile: testcerts.New(t).CAFile}).Build()
		must.NoError(t, err)
		test.EqOp(t, "x", built.ServerName)
		test.NotNil(t, built.RootCAs)

		built, err = new(config.ClientTLS{Enabled: true, InsecureSkipVerify: true}).Build()
		must.NoError(t, err)
		test.True(t, built.InsecureSkipVerify)
	})

	T.Run("refuses settings that contradict each other", func(t *testing.T) {
		t.Parallel()

		_, err := new(config.ClientTLS{CAFile: testcerts.New(t).CAFile}).Build()
		test.Error(t, err)
	})

	T.Run("refuses a CA file it cannot use", func(t *testing.T) {
		t.Parallel()

		_, err := new(config.ClientTLS{Enabled: true, CAFile: filepath.Join(t.TempDir(), "absent")}).Build()
		test.ErrorIs(t, err, os.ErrNotExist)

		empty := filepath.Join(t.TempDir(), "empty")
		must.NoError(t, os.WriteFile(empty, []byte("not PEM"), 0o600))

		_, err = new(config.ClientTLS{Enabled: true, CAFile: empty}).Build()
		test.ErrorContains(t, err, "no PEM certificate")
	})
}
