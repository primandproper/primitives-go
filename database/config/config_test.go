package databasecfg

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/database"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/pointer"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

var errStubMigrator = errors.New("stub migrator error")

type stubMigrator struct {
	err    error
	db     *sql.DB
	called bool
}

func (m *stubMigrator) Migrate(_ context.Context, db *sql.DB) error {
	m.called = true
	m.db = db
	return m.err
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			ReadConnection: ConnectionDetails{
				Host:     "localhost",
				Username: "root",
				Password: "password",
				Port:     1234,
				Database: "test",
			},
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})
}

func TestConnectionDetails_LoadFromURL(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		exampleURI := "postgres://dbuser:hunter2@pgdatabase:5432/database?sslmode=disable"

		d := &ConnectionDetails{}

		test.NoError(t, d.LoadFromURL(exampleURI))

		test.EqOp(t, d.Username, "dbuser")
		test.EqOp(t, d.Password, "hunter2")
		test.EqOp(t, d.Host, "pgdatabase")
		test.EqOp(t, d.Database, "database")
		test.EqOp(t, SSLModeDisable, d.SSLMode)
	})

	T.Run("with invalid port", func(t *testing.T) {
		t.Parallel()

		exampleURI := "postgres://dbuser:hunter2@pgdatabase:5432_yo_2345/database?sslmode=disable"

		d := &ConnectionDetails{}

		test.Error(t, d.LoadFromURL(exampleURI))
	})

	T.Run("with invalid URL", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{}

		test.Error(t, d.LoadFromURL("://not-a-url"))
	})

	T.Run("with missing port", func(t *testing.T) {
		t.Parallel()

		for uri, expected := range map[string]uint16{
			"postgres://dbuser:hunter2@pgdatabase/database":   5432,
			"postgresql://dbuser:hunter2@pgdatabase/database": 5432,
			"mysql://dbuser:hunter2@mysqldatabase/database":   3306,
		} {
			d := &ConnectionDetails{}

			must.NoError(t, d.LoadFromURL(uri))
			test.EqOp(t, expected, d.Port, test.Sprint(uri))
		}
	})

	T.Run("with a port that does not fit", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{}
		test.Error(t, d.LoadFromURL("postgres://dbuser:hunter2@pgdatabase:70000/database"))
		test.EqOp(t, ConnectionDetails{}, *d)
	})

	T.Run("with a Unix socket directory for a host", func(t *testing.T) {
		t.Parallel()

		for uri, expected := range map[string]string{
			"postgres://u:p@%2Fvar%2Frun%2Fpostgresql:5432/app":               "/var/run/postgresql",
			"postgres://u:p@%2Fvar%2Frun%2Fpostgresql/app":                    "/var/run/postgresql",
			"postgres://u:p@[%2Fcloudsql%2Fproject:region:instance]:5432/app": "/cloudsql/project:region:instance",
		} {
			d := &ConnectionDetails{}
			must.NoError(t, d.LoadFromURL(uri), must.Sprint(uri))
			test.EqOp(t, expected, d.Host)
			test.EqOp(t, 5432, d.Port)
			test.EqOp(t, "app", d.Database)

			fromURI := &ConnectionDetails{}
			must.NoError(t, fromURI.LoadFromURL(d.URI()))
			test.EqOp(t, d.WithDefaults(), *fromURI)
		}
	})

	T.Run("with a host that is not validly encoded", func(t *testing.T) {
		t.Parallel()

		for _, uri := range []string{
			"postgres://u:p@%2Fvar%zz:5432/app",
			"postgres://u:p@[%2Fvar]run:5432/app",
			"postgres://u:p@[my%20db]:5432/app",
		} {
			d := &ConnectionDetails{}
			test.Error(t, d.LoadFromURL(uri), test.Sprint(uri))
			test.EqOp(t, ConnectionDetails{}, *d)
		}
	})

	T.Run("keeps sslmode and sslrootcert", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{}
		must.NoError(t, d.LoadFromURL("postgres://u:p@db:5432/app?sslmode=verify-full&sslrootcert=/ca.pem"))

		test.EqOp(t, SSLModeVerifyFull, d.SSLMode)
		test.EqOp(t, "/ca.pem", d.SSLRootCert)
		test.StrContains(t, d.PostgresDSN(), "sslmode=verify-full sslrootcert='/ca.pem'")

		fromURI := &ConnectionDetails{}
		must.NoError(t, fromURI.LoadFromURL(d.URI()))
		test.EqOp(t, *d, *fromURI)
	})

	T.Run("an sslmode this package does not know cannot inject parameters", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{}
		must.NoError(t, d.LoadFromURL("postgres://u:p@db:5432/app?sslmode=disable%20host=evil"))

		test.Error(t, d.ValidateWithContext(t.Context()))
		test.StrContains(t, d.PostgresDSN(), "sslmode='disable host=evil'")
	})

	T.Run("without sslmode", func(t *testing.T) {
		t.Parallel()

		exampleURI := "postgres://dbuser:hunter2@pgdatabase:5432/database"

		d := &ConnectionDetails{}
		must.NoError(t, d.LoadFromURL(exampleURI))

		test.EqOp(t, "", d.SSLMode)
		test.StrContains(t, d.PostgresDSN(), "sslmode=verify-full")
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("sets all defaults on zero-value config", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}.WithDefaults()

		test.EqOp(t, ProviderPostgres, cfg.Provider)
		test.EqOp(t, defaultPingWaitPeriod, cfg.PingWaitPeriod.Duration())
		test.EqOp(t, uint64(defaultMaxPingAttempts), cfg.MaxPingAttempts)
		must.NotNil(t, cfg.ConnMaxLifetime)
		test.EqOp(t, defaultConnMaxLifetime, cfg.ConnMaxLifetime.Duration())
		must.NotNil(t, cfg.MaxIdleConns)
		test.EqOp(t, uint16(defaultMaxIdleConns), *cfg.MaxIdleConns)
		must.NotNil(t, cfg.MaxOpenConns)
		test.EqOp(t, uint16(defaultMaxOpenConns), *cfg.MaxOpenConns)
	})

	T.Run("does not override set values", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			Provider:        "custom",
			PingWaitPeriod:  config.Duration(5 * time.Second),
			ConnMaxLifetime: pointer.To(config.Duration(1 * time.Hour)),
			MaxIdleConns:    pointer.To[uint16](10),
			MaxOpenConns:    pointer.To[uint16](20),
		}.WithDefaults()

		test.EqOp(t, "custom", cfg.Provider)
		test.EqOp(t, 5*time.Second, cfg.PingWaitPeriod.Duration())
		test.EqOp(t, 1*time.Hour, cfg.ConnMaxLifetime.Duration())
		test.EqOp(t, uint16(10), *cfg.MaxIdleConns)
		test.EqOp(t, uint16(20), *cfg.MaxOpenConns)
	})

	// Zero is a setting of its own for each pool knob, not "unset": database/sql
	// reads it as no idle connections, no open-connection limit, and no age
	// limit. A config that says so has to keep saying so.
	T.Run("keeps an explicit zero pool setting", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			ConnMaxLifetime: pointer.To(config.Duration(0)),
			MaxIdleConns:    pointer.To[uint16](0),
			MaxOpenConns:    pointer.To[uint16](0),
		}

		resolved := cfg.WithDefaults()
		test.EqOp(t, time.Duration(0), resolved.ConnMaxLifetime.Duration())
		test.EqOp(t, uint16(0), *resolved.MaxIdleConns)
		test.EqOp(t, uint16(0), *resolved.MaxOpenConns)

		test.EqOp(t, time.Duration(0), cfg.GetConnMaxLifetime())
		test.EqOp(t, 0, cfg.GetMaxIdleConns())
		test.EqOp(t, 0, cfg.GetMaxOpenConns())
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}
		_ = cfg.WithDefaults()

		test.Eq(t, Config{}, cfg)
	})
}

func TestConfig_GetReadConnectionString(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			ReadConnection: ConnectionDetails{
				Username: "user",
				Password: "pass",
				Database: "db",
				Host:     "localhost",
				Port:     5432,
			},
		}

		expected := "user='user' password='pass' database='db' host='localhost' port=5432 sslmode=verify-full"
		test.EqOp(t, expected, cfg.GetReadConnectionString())
	})
}

func TestConfig_GetWriteConnectionString(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			WriteConnection: ConnectionDetails{
				Username: "writer",
				Password: "secret",
				Database: "mydb",
				Host:     "writehost",
				Port:     5433,
			},
		}

		expected := "user='writer' password='secret' database='mydb' host='writehost' port=5433 sslmode=verify-full"
		test.EqOp(t, expected, cfg.GetWriteConnectionString())
	})
}

func TestConfig_GetMaxPingAttempts(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{MaxPingAttempts: 42}
		test.EqOp(t, uint64(42), cfg.GetMaxPingAttempts())
	})

	T.Run("returns default when zero", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}
		test.EqOp(t, uint64(defaultMaxPingAttempts), cfg.GetMaxPingAttempts())
	})
}

func TestConfig_GetPingWaitPeriod(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{PingWaitPeriod: config.Duration(3 * time.Second)}
		test.EqOp(t, 3*time.Second, cfg.GetPingWaitPeriod())
	})
}

func TestConfig_GetMaxIdleConns(T *testing.T) {
	T.Parallel()

	T.Run("returns default when zero", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}
		test.EqOp(t, 5, cfg.GetMaxIdleConns())
	})

	T.Run("returns set value", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{MaxIdleConns: pointer.To[uint16](12)}
		test.EqOp(t, 12, cfg.GetMaxIdleConns())
	})
}

func TestConfig_GetMaxOpenConns(T *testing.T) {
	T.Parallel()

	T.Run("returns default when zero", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}
		test.EqOp(t, 7, cfg.GetMaxOpenConns())
	})

	T.Run("returns set value", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{MaxOpenConns: pointer.To[uint16](15)}
		test.EqOp(t, 15, cfg.GetMaxOpenConns())
	})
}

func TestConfig_GetConnMaxLifetime(T *testing.T) {
	T.Parallel()

	T.Run("returns default when zero", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}
		test.EqOp(t, 30*time.Minute, cfg.GetConnMaxLifetime())
	})

	T.Run("a negative value is refused by validation rather than defaulted", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:        ProviderSQLite,
			ReadConnection:  ConnectionDetails{Database: "/tmp/test.db"},
			ConnMaxLifetime: pointer.To(config.Duration(-1 * time.Second)),
		}
		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("returns set value", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{ConnMaxLifetime: pointer.To(config.Duration(1 * time.Hour))}
		test.EqOp(t, 1*time.Hour, cfg.GetConnMaxLifetime())
	})
}

func TestConfig_GetLogQueries(T *testing.T) {
	T.Parallel()

	T.Run("defaults to false", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}
		test.EqOp(t, false, cfg.GetLogQueries())
	})

	T.Run("returns set value", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{LogQueries: true}
		test.EqOp(t, true, cfg.GetLogQueries())
	})
}

func TestConfig_ValidateWithContext_additional(T *testing.T) {
	T.Parallel()

	T.Run("valid with all fields", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			ReadConnection: ConnectionDetails{
				Host:     "localhost",
				Username: "root",
				Password: "password",
				Port:     5432,
				Database: "test",
			},
			WriteConnection: ConnectionDetails{
				Host:     "localhost",
				Username: "root",
				Password: "password",
				Port:     5432,
				Database: "test",
			},
		}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("sqlite validates with only a database file path", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:       ProviderSQLite,
			ReadConnection: ConnectionDetails{Database: "/tmp/test.db"},
		}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("sqlite requires a database file path", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: ProviderSQLite}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("rejects an incomplete write connection", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			ReadConnection: ConnectionDetails{
				Host:     "localhost",
				Username: "root",
				Password: "password",
				Port:     5432,
				Database: "test",
			},
			// Missing everything but Host — a supplied write connection is validated.
			WriteConnection: ConnectionDetails{Host: "writehost"},
		}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})
}

func TestConfig_LoadConnectionDetailsFromURL(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}
		must.NoError(t, cfg.LoadConnectionDetailsFromURL("postgres://u:p@h:1234/d"))

		test.EqOp(t, "u", cfg.ReadConnection.Username)
		test.EqOp(t, "p", cfg.ReadConnection.Password)
		test.EqOp(t, "h", cfg.ReadConnection.Host)
		test.EqOp(t, uint16(1234), cfg.ReadConnection.Port)
		test.EqOp(t, "d", cfg.ReadConnection.Database)
	})

	T.Run("with invalid URL", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}
		test.Error(t, cfg.LoadConnectionDetailsFromURL("://bad"))
	})
}

func TestConnectionDetails_String(T *testing.T) {
	T.Parallel()

	details := &ConnectionDetails{
		Username: "admin",
		Password: "hunter2-do-not-print",
		Database: "mydb",
		Host:     "dbhost",
		Port:     5432,
	}

	T.Run("redacts the password", func(t *testing.T) {
		t.Parallel()

		expected := "user='admin' password=[REDACTED] database='mydb' host='dbhost' port=5432 sslmode=verify-full"
		test.EqOp(t, expected, details.String())
	})

	T.Run("no fmt verb prints the password", func(t *testing.T) {
		t.Parallel()

		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x"} {
			test.StrNotContains(t, fmt.Sprintf(format, details), "hunter2", test.Sprintf("pointer, %s", format))
			test.StrNotContains(t, fmt.Sprintf(format, *details), "hunter2", test.Sprintf("value, %s", format))
		}
	})

	T.Run("a structured log does not print the password", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer
		slog.New(slog.NewTextHandler(&out, nil)).Info("connecting", "details", details, "value", *details)
		slog.New(slog.NewJSONHandler(&out, nil)).Info("connecting", "details", details, "value", *details)

		test.StrNotContains(t, out.String(), "hunter2")
	})

	T.Run("the DSN carries it", func(t *testing.T) {
		t.Parallel()

		test.StrContains(t, details.PostgresDSN(), "password='hunter2-do-not-print'")
	})
}

func TestConnectionDetails_PostgresDSN(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Username: "admin",
			Password: "secret",
			Database: "mydb",
			Host:     "dbhost",
			Port:     5432,
		}

		expected := "user='admin' password='secret' database='mydb' host='dbhost' port=5432 sslmode=verify-full"
		test.EqOp(t, expected, d.PostgresDSN())
	})

	T.Run("quotes and escapes values so they cannot inject parameters", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Username: "admin",
			Password: "p'w s host=evil",
			Database: "mydb",
			Host:     "dbhost",
			Port:     5432,
		}

		// The password's space, single-quote, and "host=evil" payload must stay
		// inside the quoted value rather than adding a second host= parameter.
		expected := `user='admin' password='p\'w s host=evil' database='mydb' host='dbhost' port=5432 sslmode=verify-full`
		test.EqOp(t, expected, d.PostgresDSN())
	})

	T.Run("SSLMode disable emits sslmode=disable", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Username: "admin",
			Password: "secret",
			Database: "mydb",
			Host:     "dbhost",
			Port:     5432,
			SSLMode:  SSLModeDisable,
		}

		test.StrContains(t, d.PostgresDSN(), "sslmode=disable")
	})
}

func TestConnectionDetails_URI(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Username: "admin",
			Password: "secret",
			Database: "mydb",
			Host:     "dbhost",
			Port:     5432,
		}

		expected := "postgres://admin:secret@dbhost:5432/mydb?sslmode=verify-full"
		test.EqOp(t, expected, d.URI())
	})

	T.Run("SSLMode disable emits sslmode=disable", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Username: "admin",
			Password: "secret",
			Database: "mydb",
			Host:     "dbhost",
			Port:     5432,
			SSLMode:  SSLModeDisable,
		}

		test.EqOp(t, "postgres://admin:secret@dbhost:5432/mydb?sslmode=disable", d.URI())
	})

	T.Run("escapes credentials with special characters", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Username: "ad@min",
			Password: "p@ss/word?x",
			Database: "mydb",
			Host:     "dbhost",
			Port:     5432,
		}

		// The URL round-trips: parsing the result must recover the exact password.
		parsed, err := url.Parse(d.URI())
		must.NoError(t, err)
		pw, ok := parsed.User.Password()
		test.True(t, ok)
		test.EqOp(t, "p@ss/word?x", pw)
	})
}

func TestConnectionDetails_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("valid", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Username: "user",
			Password: "pass",
			Database: "db",
			Host:     "host",
			Port:     5432,
		}

		test.NoError(t, d.ValidateWithContext(t.Context()))
	})

	T.Run("missing fields", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{}
		test.Error(t, d.ValidateWithContext(t.Context()))
	})
}

func TestConnectionDetails_MySQLDSN(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Username: "admin",
			Password: "secret",
			Database: "mydb",
			Host:     "dbhost",
			Port:     3306,
		}

		expected := "admin:secret@tcp(dbhost:3306)/mydb?parseTime=true&tls=true"
		got := d.MySQLDSN()
		test.EqOp(t, expected, got)
		// parseTime=true is required so DATETIME/TIMESTAMP scan into time.Time.
		test.StrContains(t, got, "parseTime=true")
	})

	T.Run("escapes a password with special characters", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Username: "admin",
			Password: "p@ss/w:rd",
			Database: "mydb",
			Host:     "dbhost",
			Port:     3306,
		}

		// The driver's own DSN parser must recover the exact credentials, proving the
		// '@', '/', and ':' in the password didn't corrupt the DSN.
		parsed, err := mysqldriver.ParseDSN(d.MySQLDSN())
		must.NoError(t, err)
		test.EqOp(t, "admin", parsed.User)
		test.EqOp(t, "p@ss/w:rd", parsed.Passwd)
		test.EqOp(t, "dbhost:3306", parsed.Addr)
		test.EqOp(t, "mydb", parsed.DBName)
		test.True(t, parsed.ParseTime)
	})
}

func TestConnectionDetails_SQLiteDSN(T *testing.T) {
	T.Parallel()

	T.Run("file path", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Database: "/tmp/test.db",
		}

		test.EqOp(t, "/tmp/test.db", d.SQLiteDSN())
	})

	T.Run("memory", func(t *testing.T) {
		t.Parallel()

		d := &ConnectionDetails{
			Database: ":memory:",
		}

		test.EqOp(t, ":memory:", d.SQLiteDSN())
	})
}

func TestConfig_GetReadConnectionString_ProviderAware(T *testing.T) {
	T.Parallel()

	T.Run("postgres provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderPostgres,
			ReadConnection: ConnectionDetails{
				Username: "user",
				Password: "pass",
				Database: "db",
				Host:     "localhost",
				Port:     5432,
			},
		}

		expected := "user='user' password='pass' database='db' host='localhost' port=5432 sslmode=verify-full"
		test.EqOp(t, expected, cfg.GetReadConnectionString())
	})

	T.Run("mysql provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderMySQL,
			ReadConnection: ConnectionDetails{
				Username: "user",
				Password: "pass",
				Database: "db",
				Host:     "localhost",
				Port:     3306,
			},
		}

		expected := "user:pass@tcp(localhost:3306)/db?parseTime=true&tls=true"
		test.EqOp(t, expected, cfg.GetReadConnectionString())
	})

	T.Run("sqlite provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderSQLite,
			ReadConnection: ConnectionDetails{
				Database: "/tmp/test.db",
			},
		}

		test.EqOp(t, "/tmp/test.db", cfg.GetReadConnectionString())
	})
}

func TestConfig_GetWriteConnectionString_ProviderAware(T *testing.T) {
	T.Parallel()

	T.Run("mysql provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderMySQL,
			WriteConnection: ConnectionDetails{
				Username: "writer",
				Password: "secret",
				Database: "mydb",
				Host:     "writehost",
				Port:     3306,
			},
		}

		expected := "writer:secret@tcp(writehost:3306)/mydb?parseTime=true&tls=true"
		test.EqOp(t, expected, cfg.GetWriteConnectionString())
	})

	T.Run("sqlite provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderSQLite,
			WriteConnection: ConnectionDetails{
				Database: ":memory:",
			},
		}

		test.EqOp(t, ":memory:", cfg.GetWriteConnectionString())
	})
}

func TestNewDatabase(T *testing.T) {
	T.Parallel()

	T.Run("invalid provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: "invalid_provider",
		}

		client, err := NewDatabase(t.Context(), cfg, nil)
		test.Nil(t, client)
		test.ErrorIs(t, err, platformerrors.ErrUnknownProvider)
	})

	T.Run("postgres lazy open", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderPostgres,
			ReadConnection: ConnectionDetails{
				Host:     "localhost",
				Port:     5432,
				Username: "user",
				Password: "pass",
				Database: "db",
			},
			WriteConnection: ConnectionDetails{
				Host:     "localhost",
				Port:     5432,
				Username: "user",
				Password: "pass",
				Database: "db",
			},
		}

		client, err := NewDatabase(t.Context(), cfg, nil)
		must.NoError(t, err)
		must.NotNil(t, client)
	})

	T.Run("mysql lazy open", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderMySQL,
			ReadConnection: ConnectionDetails{
				Host:     "localhost",
				Port:     3306,
				Username: "user",
				Password: "pass",
				Database: "db",
			},
			WriteConnection: ConnectionDetails{
				Host:     "localhost",
				Port:     3306,
				Username: "user",
				Password: "pass",
				Database: "db",
			},
		}

		client, err := NewDatabase(t.Context(), cfg, nil)
		must.NoError(t, err)
		must.NotNil(t, client)
	})

	T.Run("sqlite in-memory", func(t *testing.T) {
		t.Parallel()

		dbPath := filepath.Join(t.TempDir(), "test.db")
		newConfig := func() *Config {
			return &Config{
				ReadConnection:  ConnectionDetails{Database: dbPath},
				WriteConnection: ConnectionDetails{Database: dbPath},
				Provider:        ProviderSQLite,
			}
		}
		cfg := newConfig()

		client, err := NewDatabase(t.Context(), cfg, nil)
		must.NoError(t, err)
		must.NotNil(t, client)

		// Built from the defaulted copy; the caller's config is as written.
		test.Eq(t, newConfig(), cfg)
	})

	T.Run("sqlite with enable database metrics and nil metrics provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:              ProviderSQLite,
			EnableDatabaseMetrics: true,
			ReadConnection: ConnectionDetails{
				Database: filepath.Join(t.TempDir(), "test.db"),
			},
			WriteConnection: ConnectionDetails{
				Database: filepath.Join(t.TempDir(), "test.db"),
			},
		}

		client, err := NewDatabase(t.Context(), cfg, nil)
		must.NoError(t, err)
		must.NotNil(t, client)
	})

	T.Run("sqlite with enable database metrics and noop metrics provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:              ProviderSQLite,
			EnableDatabaseMetrics: true,
			ReadConnection: ConnectionDetails{
				Database: filepath.Join(t.TempDir(), "test.db"),
			},
			WriteConnection: ConnectionDetails{
				Database: filepath.Join(t.TempDir(), "test.db"),
			},
		}

		client, err := NewDatabase(t.Context(), cfg, nil)
		must.NoError(t, err)
		must.NotNil(t, client)
	})

	T.Run("sqlite with migrations", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:      ProviderSQLite,
			RunMigrations: true,
			ReadConnection: ConnectionDetails{
				Database: filepath.Join(t.TempDir(), "test.db"),
			},
			WriteConnection: ConnectionDetails{
				Database: filepath.Join(t.TempDir(), "test.db"),
			},
		}

		migrator := &stubMigrator{}
		client, err := NewDatabase(t.Context(), cfg, migrator)
		must.NoError(t, err)
		must.NotNil(t, client)
		test.True(t, migrator.called)
	})

	T.Run("sqlite with bad path returns error", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: ProviderSQLite,
			ReadConnection: ConnectionDetails{
				Database: "/nonexistent/directory/that/cannot/exist/foo.db",
			},
			WriteConnection: ConnectionDetails{
				Database: "/nonexistent/directory/that/cannot/exist/foo.db",
			},
		}

		client, err := NewDatabase(t.Context(), cfg, nil)
		test.Nil(t, client)
		test.Error(t, err)
	})

	T.Run("sqlite with migrations error", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider:      ProviderSQLite,
			RunMigrations: true,
			ReadConnection: ConnectionDetails{
				Database: filepath.Join(t.TempDir(), "test.db"),
			},
			WriteConnection: ConnectionDetails{
				Database: filepath.Join(t.TempDir(), "test.db"),
			},
		}

		migrator := &stubMigrator{err: errStubMigrator}
		client, err := NewDatabase(t.Context(), cfg, migrator)
		test.Nil(t, client)
		test.ErrorIs(t, err, errStubMigrator)
		test.True(t, migrator.called)

		// The caller got no client to close, so the pool must already be closed.
		must.NotNil(t, migrator.db)
		test.ErrorContains(t, migrator.db.PingContext(t.Context()), "database is closed")
	})
}

// closeRecorder is a database.Client that exposes no raw access.
type closeRecorder struct {
	database.Client
	closeErr error
	closed   int
}

func (c *closeRecorder) Close() error {
	c.closed++
	return c.closeErr
}

// rawCloseRecorder is a closeRecorder that does.
type rawCloseRecorder struct {
	closeRecorder
}

func (*rawCloseRecorder) ReadDB() *sql.DB  { return nil }
func (*rawCloseRecorder) WriteDB() *sql.DB { return nil }

func TestMigrateOrClose(T *testing.T) {
	T.Parallel()

	T.Run("leaves the client open when migrations succeed", func(t *testing.T) {
		t.Parallel()

		client := &rawCloseRecorder{}

		test.NoError(t, migrateOrClose(t.Context(), client, &stubMigrator{}))
		test.EqOp(t, 0, client.closed)
	})

	T.Run("closes the client and joins the close error when migrations fail", func(t *testing.T) {
		t.Parallel()

		closeErr := errors.New("close")
		client := &rawCloseRecorder{closeRecorder{closeErr: closeErr}}

		err := migrateOrClose(t.Context(), client, &stubMigrator{err: errStubMigrator})
		test.ErrorIs(t, err, errStubMigrator)
		test.ErrorIs(t, err, closeErr)
		test.EqOp(t, 1, client.closed)
	})

	T.Run("closes a client with no raw access", func(t *testing.T) {
		t.Parallel()

		client := &closeRecorder{}
		migrator := &stubMigrator{}

		test.ErrorContains(t, migrateOrClose(t.Context(), client, migrator), "raw access")
		test.False(t, migrator.called)
		test.EqOp(t, 1, client.closed)
	})
}
