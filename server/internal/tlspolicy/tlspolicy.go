// Package tlspolicy is the one place the HTTP and gRPC servers get their TLS
// parameters from.
//
// The two servers each used to spell the same curve list, floor and cipher
// suites, and a key exchange policy is exactly the kind of thing that can be
// got wrong twice: one server would have learned about post-quantum key
// exchange and the other would have gone on refusing it.
package tlspolicy

import "crypto/tls"

// Options is what a deployment may choose about the policy. The zero value is
// the default, and what almost every server should serve on.
//
// The two are contradictory together, because the hybrid key exchanges exist
// only in TLS 1.3, and both servers' configs refuse the pair.
type Options struct {
	// AllowTLS12 lowers the floor from TLS 1.3 to TLS 1.2.
	AllowTLS12 bool
	// RequirePostQuantumKeyExchange drops the classical key exchanges, so a
	// client that offers no hybrid fails the handshake.
	RequirePostQuantumKeyExchange bool
}

// ServerConfig returns the TLS parameters a server in this module serves with.
// The caller adds its certificates; nothing here names one.
//
// The floor is TLS 1.3, and a client that cannot speak it fails the handshake.
// A TLS-terminating load balancer in front of the server is itself the client,
// so it has to speak TLS 1.3 to its backends. Options.AllowTLS12 exists for one
// that cannot: an AWS Application Load Balancer, the common case, offers its
// targets TLS 1.3 only if one of its HTTPS listeners uses a TLS 1.3 security
// policy, and otherwise fails both its traffic and its HTTPS health checks
// against a TLS 1.3 floor. A TLS 1.2 client is held to the ECDHE AEAD suites.
//
// The server offers the hybrid post-quantum key exchanges, which pair ML-KEM
// with a classical curve so that a recorded session stays private unless both
// are broken. The classical curves stay as a fallback, so a TLS 1.3 client that
// has never heard of ML-KEM still connects — classically, and that session can
// be recorded now and decrypted later. Options.RequirePostQuantumKeyExchange
// refuses such a client instead. It is for a deployment that controls both
// ends, and is not the default because plenty of real clients have no ML-KEM.
//
// The list is explicit rather than left to crypto/tls's defaults on purpose. An
// explicit list is not subject to GODEBUG=tlsmlkem=0, and it was an explicit
// list — P-256 and X25519, copied from advice that predates ML-KEM — that kept
// these servers classical-only for as long as Go had been offering better.
//
// crypto/tls ignores the order of CurvePreferences and prefers the post-quantum
// exchanges itself; the order below is for the reader.
//
// This governs key exchange only. The certificate is whatever the deployment
// supplies, and no public CA issues a post-quantum one yet.
func ServerConfig(opts Options) *tls.Config {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{
			tls.X25519MLKEM768,
			tls.SecP256r1MLKEM768,
			tls.SecP384r1MLKEM1024,
		},
	}

	if !opts.RequirePostQuantumKeyExchange {
		cfg.CurvePreferences = append(cfg.CurvePreferences, tls.X25519, tls.CurveP256)
	}

	if opts.AllowTLS12 {
		cfg.MinVersion = tls.VersionTLS12
		// CipherSuites constrains TLS 1.2 only; the TLS 1.3 suites are not
		// configurable, which is why the default names none.
		cfg.CipherSuites = []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305,
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		}
	}

	return cfg
}
