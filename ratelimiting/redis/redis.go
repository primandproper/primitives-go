package redis

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/internal/redisclient"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/ratelimiting"
	"github.com/primandproper/primitives-go/v3/ratelimiting/internal/limitername"

	validation "github.com/go-ozzo/ozzo-validation/v4"
	"github.com/redis/go-redis/v9"
)

// Config configures a Redis-backed rate limiter.
type Config struct {
	// Name identifies this limiter in Redis and is part of every key it writes.
	// It is required, and may hold no colon or whitespace.
	//
	// Limiters sharing a Redis need different names unless they are replicas of
	// one limiter. Two that share a name share their counts, and each trims them
	// to its own window.
	Name      string        `env:"NAME"      json:"name,omitempty"      yaml:"name,omitempty"`
	Username  string        `env:"USERNAME"  json:"username,omitempty"  yaml:"username,omitempty"`
	Password  config.Secret `env:"PASSWORD"  json:"password,omitzero"   yaml:"password,omitempty"`
	Addresses []string      `env:"ADDRESSES" json:"addresses,omitempty" yaml:"addresses,omitempty"`
	// TLS encrypts the connection. It is off by default, in which case the
	// password and everything else travel in the clear.
	TLS config.ClientTLS `envPrefix:"TLS_" json:"tls,omitzero" yaml:"tls,omitempty"`
	// Cluster declares that Addresses reaches a Redis Cluster. Two or more
	// addresses already imply one; set it when a cluster is reached through a
	// single address, where Allow otherwise fails with MOVED for a
	// key another node holds.
	Cluster bool `env:"CLUSTER" json:"cluster,omitempty" yaml:"cluster,omitempty"`
	// DB is the index of the database to select. A cluster has only database 0,
	// so any other index is an error with one.
	DB int `env:"DB" json:"db,omitempty" yaml:"db,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config struct.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg,
		validation.Field(&cfg.Name, validation.By(limitername.Validate)),
		validation.Field(&cfg.Addresses, validation.Required, validation.Length(1, 0)),
		validation.Field(&cfg.TLS, validation.By(func(any) error { return cfg.TLS.ValidateWithContext(ctx) })),
		validation.Field(&cfg.DB, validation.By(func(any) error {
			return redisclient.ValidateDB(cfg.DB, cfg.Addresses, cfg.Cluster)
		})),
	)
}

// slidingWindowScript decides one request and reports everything a
// ratelimiting.Decision holds, atomically and in one round trip. It returns
// {allowed, remaining, retry_ms, reset_ms}.
//
// The time comes from Redis, not from the caller. Replicas with different clocks
// would otherwise trim each other's entries early, or write entries already due
// to be trimmed, and under-enforce a short window.
//
// A request of cost n is n members, so ZCARD is the amount spent. Each member
// needs a distinct name: ZADD on an existing member only updates its score, so a
// repeated one would not be counted. An entry leaves the window once its score is
// window_ms old, which is what both waits measure.
const slidingWindowScript = `
local key = KEYS[1]
local window_ms = tonumber(ARGV[1])
local limit = tonumber(ARGV[2])
local cost = tonumber(ARGV[3])
local member = ARGV[4]

local time = redis.call('TIME')
local now = tonumber(time[1]) * 1000 + math.floor(tonumber(time[2]) / 1000)

local function wait_for(rank)
    local entry = redis.call('ZRANGE', key, rank, rank, 'WITHSCORES')
    return math.max(tonumber(entry[2]) + window_ms - now, 0)
end

redis.call('ZREMRANGEBYSCORE', key, '-inf', now - window_ms)
local count = redis.call('ZCARD', key)

local allowed = 0
local retry_ms = 0
if count + cost <= limit then
    allowed = 1
    for i = 1, cost do
        redis.call('ZADD', key, now, member .. ':' .. i)
    end
    redis.call('PEXPIRE', key, window_ms * 2)
    count = count + cost
elseif cost <= limit then
    -- Room appears once the oldest (count + cost - limit) entries have left.
    retry_ms = wait_for(count + cost - limit - 1)
end

local reset_ms = 0
if count > 0 then
    reset_ms = wait_for(-1)
end

return {allowed, math.max(limit - count, 0), retry_ms, reset_ms}
`

// scriptResults is how many values slidingWindowScript returns.
const scriptResults = 4

type redisClient interface {
	Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd
	Close() error
}

const redisName = "redis_rate_limiter"

var _ ratelimiting.RateLimiter = (*RateLimiter)(nil)

// RateLimiter is the Redis ratelimiting.RateLimiter implementation. It is
// exported, and returned by NewRedisRateLimiter, so a caller who has chosen
// Redis can depend on that choice rather than on the interface every limiter
// shares.
type RateLimiter struct {
	o11y            observability.Observer
	client          redisClient
	clock           clock.Clock
	allowedCounter  metrics.Int64Counter
	rejectedCounter metrics.Int64Counter
	errorCounter    metrics.Int64Counter
	name            string
	closing         teardown.Once
	requestsPerSec  float64
	burstSize       int
}

// NewRedisRateLimiter returns a RateLimiter backed by Redis using a sliding window algorithm.
//
// It takes a context so the config goes through its own ValidateWithContext
// rather than through a restatement of one of its rules: the address check here
// used to be spelled out by hand, which is how it came to be the only rule of
// the three that ran.
//
//nolint:gocritic // hugeParam: taking Config by pointer would break every caller, and this runs once
func NewRedisRateLimiter(ctx context.Context, cfg Config, requestsPerSec float64, burstSize int, opts ...Option) (*RateLimiter, error) {
	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating redis rate limiter config")
	}

	client, err := redisclient.New(redisclient.Config{
		Username:  cfg.Username,
		Password:  cfg.Password.Reveal(),
		Addresses: cfg.Addresses,
		Cluster:   cfg.Cluster,
		TLS:       cfg.TLS,
		DB:        cfg.DB,
	})
	if err != nil {
		return nil, errors.Wrap(err, "building redis client")
	}

	o := newOptions(opts)

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	allowedCounter, err := mp.NewInt64Counter(redisName + "_allowed")
	if err != nil {
		return nil, errors.Wrap(err, "creating allowed counter")
	}

	rejectedCounter, err := mp.NewInt64Counter(redisName + "_rejected")
	if err != nil {
		return nil, errors.Wrap(err, "creating rejected counter")
	}

	errorCounter, err := mp.NewInt64Counter(redisName + "_errors")
	if err != nil {
		return nil, errors.Wrap(err, "creating error counter")
	}

	return &RateLimiter{
		o11y:            observability.NewObserver(redisName, o.logger, o.tracerProvider),
		client:          client,
		clock:           o.clock,
		name:            cfg.Name,
		requestsPerSec:  requestsPerSec,
		burstSize:       burstSize,
		allowedCounter:  allowedCounter,
		rejectedCounter: rejectedCounter,
		errorCounter:    errorCounter,
	}, nil
}

// Allow spends from key's window in one round trip. See ratelimiting.RateLimiter.
//
// A request of cost n is stored as n entries, so its cost to Redis grows with n.
func (r *RateLimiter) Allow(
	ctx context.Context,
	key string,
	opts ...ratelimiting.AllowOption,
) (ratelimiting.Decision, error) {
	ctx, op := r.o11y.Begin(ctx)
	defer op.End()

	resolved, err := ratelimiting.NewAllowOptions(opts...)
	if err != nil {
		return ratelimiting.Decision{}, err
	}

	limit, windowMS := r.window()

	result, err := r.client.Eval(ctx, slidingWindowScript,
		[]string{r.redisKey(key)},
		windowMS,
		limit,
		resolved.Cost,
		identifiers.New(),
	).Int64Slice()
	if err != nil {
		r.errorCounter.Add(ctx, 1)
		return ratelimiting.Decision{}, err
	}

	if len(result) != scriptResults {
		r.errorCounter.Add(ctx, 1)
		return ratelimiting.Decision{}, errors.Newf("rate limit script returned %d values, expected %d", len(result), scriptResults)
	}

	decision := ratelimiting.Decision{
		Allowed:    result[0] == 1,
		Limit:      limit,
		Remaining:  result[1],
		RetryAfter: time.Duration(result[2]) * time.Millisecond,
		// The script reports a wait rather than a time, and it is added to this
		// process's clock. A time on Redis's clock would be off by the skew
		// between the two for every caller that subtracts its own time from it.
		ResetAt: r.clock.Now().Add(time.Duration(result[3]) * time.Millisecond),
	}

	if decision.Allowed {
		r.allowedCounter.Add(ctx, 1)
	} else {
		r.rejectedCounter.Add(ctx, 1)
	}

	return decision, nil
}

// window maps the token-bucket-style (requestsPerSec, burstSize) config onto a
// sliding window: allow up to `limit` requests per window, where the window is
// the time to accrue a full burst at the steady rate (burst / rate seconds).
// This honors BurstSize and avoids the old int64(requestsPerSec) truncation
// that floored any sub-1 rate to a limit of 0 (rejecting everything).
func (r *RateLimiter) window() (limit, windowMS int64) {
	limit = max(int64(r.burstSize), 1)

	perSec := r.requestsPerSec
	if perSec <= 0 {
		perSec = 1
	}

	return limit, max(int64(math.Ceil(float64(limit)/perSec*1000)), 1)
}

// redisKey namespaces a caller's key inside Redis, under this limiter's name.
//
// The name holds no colon (see Config), so the first one after it always ends
// it, and no name and key can combine to spell another limiter's key.
func (r *RateLimiter) redisKey(key string) string {
	return fmt.Sprintf("ratelimit:%s:%s", r.name, key)
}

// Close closes the underlying Redis client.
func (r *RateLimiter) Close() error {
	return r.Shutdown(context.Background())
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done. The two share one release: whichever is called
// first performs it, and both report how it went.
func (r *RateLimiter) Shutdown(ctx context.Context) error {
	return r.closing.Do(ctx, r.client.Close)
}
