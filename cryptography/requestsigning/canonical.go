package requestsigning

import (
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/primandproper/primitives-go/v3/cryptography/hashing"
	"github.com/primandproper/primitives-go/v3/cryptography/hashing/sha256"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"golang.org/x/net/http/httpguts"
)

const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"

	portHTTP  = "80"
	portHTTPS = "443"
)

// requestTarget is the part of a v2 signature that says where a request is
// going, each field already in the form it is signed in.
type requestTarget struct {
	method string
	host   string
	path   string
	query  string
}

// signingPayloadV2 renders the bytes a v2 signature covers; doc.go has the
// layout. The fields are joined by newlines, so none may contain one:
// newRequestTarget refuses a request where one does.
//
// The body goes in as a digest, so the material is a few hundred bytes however
// large the body is, and it is hashed once however many keys sign it.
func signingPayloadV2(timestamp int64, target requestTarget, body []byte) []byte {
	return []byte(strings.Join([]string{
		SchemeV2,
		strconv.FormatInt(timestamp, 10),
		target.method,
		target.host,
		target.path,
		target.query,
		hashing.Hex(sha256.NewSHA256Hasher(), body),
	}, "\n"))
}

// outboundTarget reads the target of a request about to be sent, from the
// fields http.Transport builds the request line and Host header from.
//
// RequestURI is ignored, as the transport ignores it: on a request a proxy is
// forwarding it still holds what the proxy received.
func outboundTarget(req *http.Request) (requestTarget, error) {
	if req.URL == nil {
		return requestTarget{}, platformerrors.Wrap(platformerrors.ErrNilInputParameter, "nil request URL")
	}

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}

	host, err := canonicalHost(host, defaultPort(req.URL.Scheme))
	if err != nil {
		return requestTarget{}, err
	}

	return newRequestTarget(req.Method, host, req.URL.RequestURI())
}

// inboundTarget reads the target of a received request, or reports why there is
// no telling. publicHosts is what WithPublicHosts resolved to, nil when it was
// not given.
//
// The path and query come from RequestURI, which is the request line as it
// arrived. URL has been parsed, and a middleware such as http.StripPrefix may
// have rewritten it since.
func inboundTarget(req *http.Request, publicHosts []string) (requestTarget, error) {
	var (
		host string
		err  error
	)

	if publicHosts != nil {
		host, err = matchPublicHost(req.Host, publicHosts)
	} else {
		host, err = canonicalHost(req.Host, defaultPort(inboundScheme(req)))
	}

	if err != nil {
		return requestTarget{}, err
	}

	uri := req.RequestURI
	if uri == "" {
		// Not from a server: a request built in memory and verified there.
		if req.URL == nil {
			return requestTarget{}, platformerrors.Wrap(platformerrors.ErrNilInputParameter, "nil request URL")
		}

		uri = req.URL.RequestURI()
	}

	return newRequestTarget(req.Method, host, uri)
}

// newRequestTarget assembles a target from a canonical host and a request-line
// URI, refusing one whose fields could run together.
func newRequestTarget(method, host, uri string) (requestTarget, error) {
	if method == "" {
		// What net/http sends for an empty method.
		method = http.MethodGet
	}

	path, query := splitRequestURI(uri)

	target := requestTarget{
		method: strings.ToUpper(method),
		host:   host,
		path:   path,
		query:  query,
	}

	// net/http refuses to send or accept any of these, so this is only reached
	// by a request assembled by hand. Without it, a newline moved from the path
	// to the query would leave the signed material unchanged.
	if strings.Contains(target.method+target.host+target.path+target.query, "\n") {
		return requestTarget{}, platformerrors.New("request method, host, path or query contains a newline")
	}

	return target, nil
}

// splitRequestURI separates a request-line URI into the path and raw query that
// get signed, neither one decoded. An absolute-form URI, which is what a client
// sends to a proxy, loses its scheme and authority first.
func splitRequestURI(uri string) (path, query string) {
	if !strings.HasPrefix(uri, "/") {
		head, _, _ := strings.Cut(uri, "?")

		if scheme, _, found := strings.Cut(head, "://"); found {
			uri = uri[len(scheme)+len("://"):]

			if start := strings.IndexAny(uri, "/?"); start >= 0 {
				uri = uri[start:]
			} else {
				uri = ""
			}
		}
	}

	path, query, _ = strings.Cut(uri, "?")
	if path == "" {
		path = "/"
	}

	return path, query
}

// canonicalHost renders a host the way v2 signs it: as net/http puts it on the
// wire (punycode, no IPv6 zone), lower-cased, and without its port when that
// port is one of dropPorts.
func canonicalHost(host string, dropPorts ...string) (string, error) {
	ascii, err := httpguts.PunycodeHostPort(host)
	if err != nil {
		return "", platformerrors.Wrapf(err, "encoding host %q", host)
	}

	ascii = strings.ToLower(ascii)

	name, port, err := net.SplitHostPort(ascii)
	if err != nil {
		// No port, which SplitHostPort reports as an error.
		name, port = strings.TrimSuffix(strings.TrimPrefix(ascii, "["), "]"), ""
	}

	// A colon in the name means an IPv6 literal, the only host with a zone and
	// the only one that needs its brackets back.
	if strings.Contains(name, ":") {
		name, _, _ = strings.Cut(name, "%")
		name = "[" + name + "]"
	}

	if name == "" {
		return "", platformerrors.Wrap(platformerrors.ErrEmptyInputParameter, "request names no host")
	}

	if port == "" || slices.Contains(dropPorts, port) {
		return name, nil
	}

	return name + ":" + port, nil
}

// canonicalPublicHost is canonicalHost for a verifier that has been told its
// public hosts. Such a verifier is usually behind something that terminated
// TLS, so its own connection does not say which scheme the signer used, and
// either scheme's default port counts as no port.
func canonicalPublicHost(host string) (string, error) {
	return canonicalHost(host, portHTTP, portHTTPS)
}

// matchPublicHost reports the canonical form of host if it is one of
// publicHosts, and an error if it is not.
func matchPublicHost(host string, publicHosts []string) (string, error) {
	canonical, err := canonicalPublicHost(host)
	if err != nil {
		return "", err
	}

	if !slices.Contains(publicHosts, canonical) {
		return "", platformerrors.Newf("host %q is not one this verifier answers for", host)
	}

	return canonical, nil
}

// canonicalPublicHosts resolves what WithPublicHosts was given. An empty list
// is an error rather than "any host", so an unset environment variable cannot
// turn the check off.
func canonicalPublicHosts(hosts []string) ([]string, error) {
	if len(hosts) == 0 {
		return nil, platformerrors.Wrap(ErrInvalidPublicHost, "no hosts given")
	}

	canonical := make([]string, 0, len(hosts))

	for _, host := range hosts {
		// A URL or a wildcard would never match a Host header, and every
		// request would be refused without saying why.
		if strings.ContainsAny(host, "/?#@* \t\r\n") {
			return nil, platformerrors.Wrapf(ErrInvalidPublicHost, "%q is not a bare host", host)
		}

		resolved, err := canonicalPublicHost(host)
		if err != nil {
			return nil, platformerrors.Wrapf(ErrInvalidPublicHost, "%q: %v", host, err)
		}

		canonical = append(canonical, resolved)
	}

	return canonical, nil
}

// inboundScheme reports the URL scheme a request arrived under, as far as the
// connection it arrived on can say.
func inboundScheme(req *http.Request) string {
	switch {
	case req.TLS != nil:
		return schemeHTTPS
	case req.URL != nil && req.URL.Scheme != "":
		return req.URL.Scheme
	default:
		return schemeHTTP
	}
}

// defaultPort is the port a URL scheme implies.
func defaultPort(scheme string) string {
	if strings.EqualFold(scheme, schemeHTTPS) {
		return portHTTPS
	}

	return portHTTP
}
