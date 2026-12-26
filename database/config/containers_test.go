package databasecfg

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/testutils/containers/mysqltest"
	"github.com/primandproper/primitives-go/v3/testutils/containers/pgtest"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/testcontainers/testcontainers-go"
)

// tlsOnlyDatabase is the database the container below refuses plaintext
// connections to. The rest of the server still takes them, because pgtest opens
// its own pool without TLS.
const tlsOnlyDatabase = "tls_only"

// enableTLSScript runs inside the postgres image's init phase. The key has to be
// owned by postgres and private to it, and a copied file is owned by root.
const enableTLSScript = `
cp /tls/server.crt /tls/server.key "$PGDATA/"
chmod 600 "$PGDATA/server.key"
echo "ssl = on" >> "$PGDATA/postgresql.conf"
sed -i '1i hostnossl ` + tlsOnlyDatabase + ` all all reject' "$PGDATA/pg_hba.conf"
`

func resolveIP(t *testing.T, host string) string {
	t.Helper()

	addrs, err := (&net.Resolver{}).LookupIP(t.Context(), "ip4", host)
	must.NoError(t, err)
	must.SliceNotEmpty(t, addrs)

	return addrs[0].String()
}

func ping(t *testing.T, driver, dsn string) error {
	t.Helper()

	db, err := sql.Open(driver, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	return db.PingContext(t.Context())
}

func TestConnectionDetails_PostgresTLS_Container(T *testing.T) {
	T.Parallel()

	ca, otherCA := newTestCA(T), newTestCA(T)
	certPEM, keyPEM := ca.issue(T, "localhost")

	file := func(path string, contents []byte) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{Reader: bytes.NewReader(contents), ContainerFilePath: path, FileMode: 0o644}
	}

	pgtest.Run(T, func(ctx context.Context, pg *pgtest.Instance) {
		_, err := pg.DB.ExecContext(ctx, "CREATE DATABASE "+tlsOnlyDatabase)
		must.NoError(T, err)

		port, err := strconv.ParseUint(pg.Port, 10, 16)
		must.NoError(T, err)

		for _, tc := range []struct {
			name, host, mode, rootCert, wantErr string
		}{
			{name: "verify-full with the right CA", host: "localhost", mode: SSLModeVerifyFull, rootCert: ca.path},
			{name: "the default with the right CA", host: "localhost", rootCert: ca.path},
			{name: "verify-full with the wrong CA", host: "localhost", mode: SSLModeVerifyFull, rootCert: otherCA.path, wantErr: "certificate"},
			{name: "verify-full with the wrong host", host: resolveIP(T, "localhost"), mode: SSLModeVerifyFull, rootCert: ca.path, wantErr: "certificate"},
			{name: "verify-ca with the wrong host", host: resolveIP(T, "localhost"), mode: SSLModeVerifyCA, rootCert: ca.path},
			{name: "require", host: "localhost", mode: SSLModeRequire},
			{name: "disable", host: "localhost", mode: SSLModeDisable, wantErr: "pg_hba.conf"},
		} {
			T.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				details := &ConnectionDetails{
					Username:    pg.Username,
					Password:    config.Secret(pg.Password),
					Database:    tlsOnlyDatabase,
					Host:        tc.host,
					Port:        uint16(port),
					SSLMode:     tc.mode,
					SSLRootCert: tc.rootCert,
				}

				for _, dsn := range []string{details.PostgresDSN(), details.URI()} {
					pingErr := ping(t, pgtest.DriverName, dsn)
					if tc.wantErr == "" {
						test.NoError(t, pingErr)
					} else {
						test.ErrorContains(t, pingErr, tc.wantErr)
					}
				}
			})
		}
	}, pgtest.WithCustomizers(testcontainers.WithFiles(
		file("/tls/server.crt", certPEM),
		file("/tls/server.key", keyPEM),
		file("/docker-entrypoint-initdb.d/enable-tls.sh", []byte(enableTLSScript)),
	)))
}

// The mysql image generates a CA and a server certificate at first start. That
// certificate names no host, which is the case verify-ca exists for.
func TestConnectionDetails_MySQLTLS_Container(T *testing.T) {
	T.Parallel()

	otherCA := newTestCA(T)

	mysqltest.Run(T, func(ctx context.Context, my *mysqltest.Instance) {
		reader, err := my.Container.CopyFileFromContainer(ctx, "/var/lib/mysql/ca.pem")
		must.NoError(T, err)
		defer func() { _ = reader.Close() }()

		caPEM, err := io.ReadAll(reader)
		must.NoError(T, err)

		caPath := filepath.Join(T.TempDir(), "ca.pem")
		must.NoError(T, os.WriteFile(caPath, caPEM, 0o600))

		host, err := my.Container.Host(ctx)
		must.NoError(T, err)
		port, err := my.Container.MappedPort(ctx, "3306/tcp")
		must.NoError(T, err)
		portNumber, err := strconv.ParseUint(port.Port(), 10, 16)
		must.NoError(T, err)

		// Refuse plaintext from here on, so connecting is proof of TLS.
		root, err := sql.Open("mysql", my.RootConnectionString(T, "tls=skip-verify"))
		must.NoError(T, err)
		defer func() { _ = root.Close() }()
		_, err = root.ExecContext(ctx, "SET GLOBAL require_secure_transport = ON")
		must.NoError(T, err)

		for _, tc := range []struct {
			name, mode, rootCert, wantErr string
		}{
			{name: "verify-ca with the right CA", mode: SSLModeVerifyCA, rootCert: caPath},
			{name: "verify-ca with the wrong CA", mode: SSLModeVerifyCA, rootCert: otherCA.path, wantErr: "certificate"},
			{name: "verify-full with a certificate for no host", mode: SSLModeVerifyFull, rootCert: caPath, wantErr: "certificate"},
			{name: "require", mode: SSLModeRequire},
			{name: "prefer", mode: SSLModePrefer},
			{name: "disable", mode: SSLModeDisable, wantErr: "insecure transport"},
		} {
			T.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				details := &ConnectionDetails{
					Username:    my.Username,
					Password:    config.Secret(my.Password),
					Database:    my.Database,
					Host:        host,
					Port:        uint16(portNumber),
					SSLMode:     tc.mode,
					SSLRootCert: tc.rootCert,
				}

				pingErr := ping(t, "mysql", details.MySQLDSN())
				if tc.wantErr == "" {
					test.NoError(t, pingErr)
				} else {
					test.ErrorContains(t, pingErr, tc.wantErr)
				}
			})
		}
	})
}
