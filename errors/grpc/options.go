package grpc

type (
	// Option configures the error-encoding interceptors.
	Option func(*config)

	config struct {
		peerDetail bool
	}
)

func newConfig(opts ...Option) *config {
	cfg := &config{}

	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	return cfg
}

// WithPeerDetail attaches the whole encoded error chain to the status details,
// so that a client's UnaryErrorDecodingInterceptor or DecodeErrorFromStatus can
// reconstruct it and errors.Is matches a sentinel across the connection.
//
// Nothing in that detail is redacted. It carries the text of every error in the
// chain, along with the file paths and function names of the stacks recorded on
// it, and anybody who receives the response can read them. Use it only on a
// server whose every caller is trusted. A gateway that receives the detail from
// such a server and answers clients of its own removes it with
// StripEncodedErrorDetail.
//
// A client that only has to tell refusals apart does not need this: see
// RegisterClientSafeReasons.
func WithPeerDetail() Option {
	return func(cfg *config) {
		cfg.peerDetail = true
	}
}
