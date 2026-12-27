// Package redisclient builds the go-redis client every Redis-backed package in
// this module talks through.
//
// Five packages — cache, distributedlock, ratelimiting, and the messagequeue
// consumer and publisher — each open their own connection from their own
// address list, and each had written the same single-node-or-cluster dispatch
// by hand. The copies disagreed on the two things that matter: whether a
// connection carries timeouts at all, and what happens when the address list is
// empty. Two of them answered the second question with a nil client, which is
// not a configuration error at startup but a nil-pointer panic on the first
// cache read.
//
// So the dispatch lives here once, with the timeouts as the shared default and
// an empty address list as an error a constructor must handle. What stays with
// each package is the interface it narrows the client to: this returns
// go-redis's UniversalClient, and every caller assigns it to a hand-written
// interface naming only the commands it issues, so a package that never
// publishes cannot publish.
package redisclient

import (
	"slices"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/redis/go-redis/v9"
)

// defaultTimeout bounds dialing and each read and write on the connection.
//
// Without it go-redis waits forever, and a Redis that has stopped answering —
// a network partition, a paused instance mid-failover — becomes an unbounded
// stall in whatever called into the cache rather than an error the caller's own
// timeout or circuit breaker can act on. One second is the value the cache and
// distributedlock copies already carried; the packages that carried none were
// the drift, not the default.
const defaultTimeout = time.Second

// Config is the connection half of a Redis-backed package's configuration:
// where the server is and who to authenticate as. Each package keeps its own
// Config with its own env tags and validation, and maps it onto this.
type Config struct {
	// Username and Password authenticate the connection. Both empty means no
	// AUTH is sent.
	Username string
	Password string

	// TLS encrypts the connection. The zero value is a plaintext one.
	TLS config.ClientTLS

	// Addresses is the server or servers to connect to. It must hold at least
	// one entry; New reports an error otherwise.
	Addresses []string

	// Cluster forces Redis Cluster mode even when a single address is given.
	//
	// Two or more addresses already imply a cluster, but a cluster reached
	// through one configuration endpoint — an ElastiCache configuration
	// endpoint, a single seed node — does not, and a client that misreads it as
	// single-node fails multi-key commands with CROSSSLOT rather than routing
	// them.
	Cluster bool

	// DB is the index of the database to select. A cluster has only database 0;
	// see ValidateDB.
	DB int
}

// ValidateDB reports whether db can be selected on the server or servers at
// addresses. It is here, rather than in each package's validation, because the
// answer depends on what New takes for a cluster: go-redis drops the index for
// one without saying so, which would put a cache or a lock in a database its
// config does not name.
func ValidateDB(db int, addresses []string, cluster bool) error {
	if db < 0 {
		return errors.Newf("redis database index %d is negative", db)
	}

	if db != 0 && (cluster || len(addresses) > 1) {
		return errors.Newf("redis database index %d cannot be used with a cluster, which has only database 0", db)
	}

	return nil
}

// New opens a Redis client for cfg: a cluster client when cfg describes a
// cluster, a single-node client otherwise.
//
// An empty address list is an error rather than a nil client. There is no
// address that means "no Redis", so a config that named none is one nobody
// finished writing, and the honest moment to say so is here — at construction,
// where the caller still has somewhere to return it to.
//
//nolint:gocritic // hugeParam: every caller builds Config as a literal, once per client
func New(cfg Config) (redis.UniversalClient, error) {
	if len(cfg.Addresses) == 0 {
		return nil, errors.Wrap(errors.ErrEmptyInputParameter, "at least one redis address is required")
	}

	if err := ValidateDB(cfg.DB, cfg.Addresses, cfg.Cluster); err != nil {
		return nil, err
	}

	tlsConfig, err := cfg.TLS.Build()
	if err != nil {
		return nil, err
	}

	return redis.NewUniversalClient(&redis.UniversalOptions{
		// Cloned because a cluster client appends the nodes it discovers to the
		// slice it is given, which would write to the caller's config.
		Addrs:         slices.Clone(cfg.Addresses),
		Username:      cfg.Username,
		Password:      cfg.Password,
		DB:            cfg.DB,
		TLSConfig:     tlsConfig,
		IsClusterMode: cfg.Cluster,
		DialTimeout:   defaultTimeout,
		ReadTimeout:   defaultTimeout,
		WriteTimeout:  defaultTimeout,
	}), nil
}
