// Package tlspolicy is the one place the HTTP and gRPC servers get their TLS
// parameters from.
//
// The two servers each used to spell the same curve list, floor and cipher
// suites, and a key exchange policy is exactly the kind of thing that can be
// got wrong twice: one server would have learned about post-quantum key
// exchange and the other would have gone on refusing it.
package tlspolicy

import "crypto/tls"

// ServerConfig returns the TLS parameters a server in this module serves with.
// The caller adds its certificates; nothing here names one.
//
// Either way the server offers the hybrid post-quantum key exchanges, which
// pair ML-KEM with a classical curve so that a recorded session stays private
// unless both are broken. What requirePostQuantumKeyExchange decides is whether
// anything else is on offer:
//
//   - false keeps the classical curves as a fallback and TLS 1.2 as the floor,
//     so a client that has never heard of ML-KEM still connects — classically.
//   - true offers only key exchanges that include ML-KEM and raises the floor
//     to TLS 1.3, the only version that can carry them. A client without one
//     fails the handshake rather than negotiating something a quantum computer
//     can later undo.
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
func ServerConfig(requirePostQuantumKeyExchange bool) *tls.Config {
	if requirePostQuantumKeyExchange {
		return &tls.Config{
			MinVersion: tls.VersionTLS13,
			CurvePreferences: []tls.CurveID{
				tls.X25519MLKEM768,
				tls.SecP256r1MLKEM768,
				tls.SecP384r1MLKEM1024,
				tls.MLKEM1024,
			},
		}
	}

	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		CurvePreferences: []tls.CurveID{
			tls.X25519MLKEM768,
			tls.SecP256r1MLKEM768,
			tls.SecP384r1MLKEM1024,
			tls.X25519,
			tls.CurveP256,
		},
		// CipherSuites constrains TLS 1.2 only; the TLS 1.3 suites are not
		// configurable.
		CipherSuites: []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305,
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		},
	}
}
