package healthcheck

import (
	"context"

	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/nilcheck"
)

// DatabaseReadyChecker checks if a database client is ready.
type DatabaseReadyChecker interface {
	IsReady(ctx context.Context) bool
}

var (
	_ Checker = (*DatabaseChecker)(nil)
	_ Checker = (*PingChecker)(nil)
)

// NewDatabaseChecker returns a Checker that uses the given client's IsReady method.
//
// A nil client is refused with errors.ErrNilInputParameter, and so is an
// interface holding a nil pointer, such as a *postgres.Client nobody built.
func NewDatabaseChecker(name string, client DatabaseReadyChecker) (*DatabaseChecker, error) {
	if nilcheck.IsNil(client) {
		return nil, errors.Wrapf(errors.ErrNilInputParameter, "building health checker %q: database client", name)
	}

	return &DatabaseChecker{name: name, client: client}, nil
}

// DatabaseChecker is the Checker over a DatabaseReadyChecker. It is exported,
// and returned by NewDatabaseChecker, so a caller can depend on the checker it
// built rather than on the Checker seam.
type DatabaseChecker struct {
	client DatabaseReadyChecker
	name   string
}

func (d *DatabaseChecker) Name() string {
	return d.name
}

func (d *DatabaseChecker) Check(ctx context.Context) error {
	if d.client == nil {
		return errors.New("database client is nil")
	}
	if !d.client.IsReady(ctx) {
		return database.ErrDatabaseNotReady
	}
	return nil
}

// Pinger is anything whose readiness is a Ping. Cache clients and message queue
// clients both are, and so is most of what a service depends on over a
// connection.
type Pinger interface {
	Ping(ctx context.Context) error
}

// CacheReadyChecker checks if a cache client is ready.
type CacheReadyChecker = Pinger

// MessageQueueReadyChecker checks if a message queue client is ready.
type MessageQueueReadyChecker = Pinger

// NewCacheChecker returns a Checker that pings the given cache client,
// refusing a nil one as NewPingChecker does.
func NewCacheChecker(name string, client CacheReadyChecker) (*PingChecker, error) {
	return NewPingChecker(name, "cache", client)
}

// NewMessageQueueChecker returns a Checker that pings the given message queue
// client, refusing a nil one as NewPingChecker does.
func NewMessageQueueChecker(name string, client MessageQueueReadyChecker) (*PingChecker, error) {
	return NewPingChecker(name, "message queue", client)
}

// NewPingChecker returns a Checker that reports whatever client.Ping says.
//
// name is the dependency's name in the probe's output; subject names the kind of
// client in the error a nil one produces, which is the only place the two
// wrappers above ever differed. They existed as separate types because the
// packages they check are separate, not because the check is — and a third
// pingable dependency would have been a third byte-identical copy.
//
// A nil client is refused with errors.ErrNilInputParameter, and so is an
// interface holding a nil pointer. A probe reporting healthy for a dependency it
// was never given is worse than no probe: it is a green check covering a wiring
// mistake.
func NewPingChecker(name, subject string, client Pinger) (*PingChecker, error) {
	if nilcheck.IsNil(client) {
		return nil, errors.Wrapf(errors.ErrNilInputParameter, "building health checker %q: %s client", name, subject)
	}

	return &PingChecker{name: name, subject: subject, client: client}, nil
}

// PingChecker is the Checker over a Pinger. It is exported, and returned by
// NewPingChecker, NewCacheChecker, and NewMessageQueueChecker, so a caller can
// depend on the checker it built rather than on the Checker seam.
type PingChecker struct {
	client  Pinger
	name    string
	subject string
}

func (p *PingChecker) Name() string {
	return p.name
}

func (p *PingChecker) Check(ctx context.Context) error {
	if p.client == nil {
		return errors.Newf("%s client is nil", p.subject)
	}

	return p.client.Ping(ctx)
}
