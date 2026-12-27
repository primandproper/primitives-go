// Package pyroscope implements profiling.Provider by pushing profiles
// continuously to a Pyroscope server.
//
// It is the provider for profiles you did not know you would need: CPU, alloc,
// in-use memory, and goroutine profiles are uploaded on a timer under the
// service name, so the profile covering an incident exists whether or not
// anyone was collecting during it. The pprof sibling is the opposite trade —
// nothing leaves the process, but somebody has to fetch a profile while the
// behavior is still happening.
//
// Profiling begins when the provider is constructed, so construction is already
// the side effect, and a provider built and discarded is still uploading until
// Shutdown.
//
// Enabling the mutex or block profiles sets the runtime's sampling rate for the
// whole process and adds the corresponding profile types to the upload set. Both
// cost something on every contended lock, which is why they are off by default.
//
// The InsecureSkipVerify flag disables TLS certificate verification on uploads — the
// pyroscope client exposes no such knob, so uploads are routed through an HTTP
// client that skips it. It exists for a self-signed internal endpoint and
// nothing else: it disables verification altogether rather than trusting a
// particular certificate.
package pyroscope

import (
	"context"
	"crypto/tls"
	"maps"
	"net/http"
	"runtime"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/profiling"

	"github.com/grafana/pyroscope-go"
)

// uploadTimeout bounds one upload, and so how long a stalled server can hold up a
// Shutdown whose context has no deadline. It is the timeout pyroscope-go gives its
// own client.
const uploadTimeout = 30 * time.Second

// NewProfilingProvider starts a Pyroscope-based profiling provider.
//
// A nil Config is an error rather than a noop. Asking this package for a
// provider is asking for Pyroscope, and handing back something that profiles
// nothing would hide the misconfiguration for the life of the process.
func NewProfilingProvider(ctx context.Context, cfg *Config, opts ...Option) (*Provider, error) {
	if cfg == nil {
		return nil, errors.Wrap(errors.ErrNilInputParameter, "nil pyroscope config")
	}

	o := newOptions(opts)
	logger := logging.EnsureLogger(o.logger)

	// Read the defaulted copy; the caller's config is never written to.
	resolved := cfg.WithDefaults()
	cfg = &resolved

	if cfg.EnableMutexProfile {
		runtime.SetMutexProfileFraction(5)
	}
	if cfg.EnableBlockProfile {
		runtime.SetBlockProfileRate(5)
	}

	profileTypes := defaultProfileTypes()
	if cfg.EnableMutexProfile {
		profileTypes = append(profileTypes, pyroscope.ProfileMutexCount, pyroscope.ProfileMutexDuration)
	}
	if cfg.EnableBlockProfile {
		profileTypes = append(profileTypes, pyroscope.ProfileBlockCount, pyroscope.ProfileBlockDuration)
	}

	tags := make(map[string]string)
	maps.Copy(tags, cfg.Tags)

	pyroCfg := pyroscope.Config{
		ApplicationName:   o.serviceName,
		ServerAddress:     cfg.ServerAddress,
		UploadRate:        cfg.UploadRate.Duration(),
		ProfileTypes:      profileTypes,
		Tags:              tags,
		Logger:            nil, // disable pyroscope's own logging; we use our logger
		BasicAuthUser:     cfg.BasicAuthUser,
		BasicAuthPassword: cfg.BasicAuthPassword.Reveal(),
	}

	if cfg.InsecureSkipVerify {
		pyroCfg.HTTPClient = unverifiedHTTPClient()
	}

	profiler, err := pyroscope.Start(pyroCfg)
	if err != nil {
		return nil, errors.Wrap(err, "starting pyroscope profiler")
	}

	logger.WithValue("server_address", cfg.ServerAddress).
		WithValue("upload_rate", cfg.UploadRate.String()).
		Info("started pyroscope profiler")

	return &Provider{
		profiler: profiler,
		logger:   logger,
		stopped:  make(chan struct{}),
	}, nil
}

// unverifiedHTTPClient is the upload client for a server whose certificate is not
// to be verified. pyroscope-go exposes no such knob, only a replacement for its
// whole client, so this restates the timeout and redirect policy that replacing
// it would otherwise lose.
func unverifiedHTTPClient() *http.Client {
	return &http.Client{
		Timeout: uploadTimeout,
		// net/http drops the Authorization header on some redirects, which turns a
		// redirecting server into a confusing 401. The redirect itself is reported.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // gated on the explicit InsecureSkipVerify config flag
		},
	}
}

func defaultProfileTypes() []pyroscope.ProfileType {
	return []pyroscope.ProfileType{
		pyroscope.ProfileCPU,
		pyroscope.ProfileAllocObjects,
		pyroscope.ProfileAllocSpace,
		pyroscope.ProfileInuseObjects,
		pyroscope.ProfileInuseSpace,
		pyroscope.ProfileGoroutines,
	}
}

var _ profiling.Provider = (*Provider)(nil)

// Provider is the Pyroscope profiling.Provider implementation. It is exported,
// and returned by NewProfilingProvider, so a caller who has chosen Pyroscope can
// depend on that choice rather than on the interface every profiler shares.
type Provider struct {
	profiler *pyroscope.Profiler
	logger   logging.Logger
	// stopped is closed once the profiler's Stop has returned, with stopErr set.
	stopped  chan struct{}
	stopErr  error
	stopOnce sync.Once
}

// Shutdown stops the profiler, waiting for uploads already in progress until ctx
// is done. Those uploads carry on after an early return, each until its own
// timeout, and a further call waits for them again.
func (p *Provider) Shutdown(ctx context.Context) error {
	// Stop takes no context and panics if called twice, so it runs once, on its own
	// goroutine.
	p.stopOnce.Do(func() {
		go func() {
			defer close(p.stopped)
			p.stopErr = p.profiler.Stop()
		}()
	})

	select {
	case <-p.stopped:
	case <-ctx.Done():
		return errors.Wrap(ctx.Err(), "waiting for pyroscope uploads")
	}

	if p.stopErr != nil {
		return errors.Wrap(p.stopErr, "stopping pyroscope profiler")
	}

	p.logger.Info("stopped pyroscope profiler")

	return nil
}
