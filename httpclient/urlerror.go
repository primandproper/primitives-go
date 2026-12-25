package httpclient

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/primandproper/primitives-go/v3/observability/logging"
)

// redactURLError returns err with every URL in it cut down to scheme, host and
// path, the way StatusError keeps only the path.
//
// http.Client strips a password from the URL it puts in a *url.Error and keeps
// the query, which is where a vendor's api_key or a signed URL's signature
// travels, and this error is bound for a log line. A Doer or RoundTripper of
// the caller's may have wrapped that *url.Error in an error of its own, carrying
// a sentinel the caller branches on, so the chain is kept whole rather than
// rebuilt: what comes back is a redactedURLError over the original, and nothing
// in the original is edited.
//
// An err with nothing to redact is returned as it is.
func redactURLError(req *http.Request, err error) error {
	if err == nil {
		return nil
	}

	var (
		copies       []*url.Error
		replacements []urlReplacement
	)

	for _, found := range urlErrors(err) {
		redacted := *found
		redacted.URL = redactURLString(found.URL, req)

		copies = append(copies, &redacted)
		replacements = append(replacements, urlReplacement{raw: found.URL, redacted: redacted.URL})
	}

	// A wrapper that formatted the request's URL itself, rather than the one
	// in the *url.Error, wrote it in one of these forms.
	if req != nil && req.URL != nil {
		redacted := logging.RedactedURL(req.URL)
		replacements = append(replacements,
			urlReplacement{raw: req.URL.String(), redacted: redacted},
			urlReplacement{raw: req.URL.Redacted(), redacted: redacted},
		)
	}

	original := err.Error()
	message := scrub(original, replacements)

	changed := message != original
	for i, redacted := range copies {
		changed = changed || redacted.URL != replacements[i].raw
	}

	if !changed {
		return err
	}

	return &redactedURLError{original: err, copies: copies, message: message}
}

// redactURLString cuts a *url.Error's URL down to scheme, host and path. The
// URL in the error is the one that failed, which after a redirect is not the
// one the caller asked for; only when it does not parse does the request's own
// URL stand in, since guessing at the bytes of an unparseable one is how a
// value would get through.
func redactURLString(raw string, req *http.Request) string {
	if parsed, err := url.Parse(raw); err == nil {
		return logging.RedactedURL(parsed)
	}

	if req != nil {
		return logging.RedactedURL(req.URL)
	}

	return ""
}

// urlErrors returns every *url.Error in err's chain, following both single and
// joined wrapping, outermost first.
func urlErrors(err error) []*url.Error {
	var (
		found []*url.Error
		stack = []error{err}
	)

	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		if current == nil {
			continue
		}

		if urlErr, ok := current.(*url.Error); ok { //nolint:errorlint // walking the chain by hand, one layer at a time.
			found = append(found, urlErr)
		}

		switch wrapper := current.(type) { //nolint:errorlint // walking the chain by hand, one layer at a time.
		case interface{ Unwrap() []error }:
			joined := wrapper.Unwrap()
			for _, j := range slices.Backward(joined) {
				stack = append(stack, j)
			}
		case interface{ Unwrap() error }:
			stack = append(stack, wrapper.Unwrap())
		}
	}

	return found
}

// urlReplacement is one URL as it may appear in an error's text, and what it
// is replaced with.
type urlReplacement struct {
	raw      string
	redacted string
}

// scrub replaces every replacement's raw URL in message, both bare and in the
// %q form *url.Error.Error prints it in. Longer URLs are matched first, so a URL
// that is a prefix of another cannot leave the tail of the longer one's query
// behind.
func scrub(message string, replacements []urlReplacement) string {
	var pairs []urlReplacement
	for i := range replacements {
		r := &replacements[i]
		if r.raw == "" || r.raw == r.redacted {
			continue
		}

		pairs = append(pairs,
			urlReplacement{raw: strconv.Quote(r.raw), redacted: strconv.Quote(r.redacted)},
			*r,
		)
	}

	if len(pairs) == 0 {
		return message
	}

	slices.SortStableFunc(pairs, func(a, b urlReplacement) int { return cmp.Compare(len(b.raw), len(a.raw)) })

	oldnew := make([]string, 0, 2*len(pairs))
	for i := range pairs {
		oldnew = append(oldnew, pairs[i].raw, pairs[i].redacted)
	}

	return strings.NewReplacer(oldnew...).Replace(message)
}

// redactedURLError is an error whose text has every URL in it redacted, and
// which still answers errors.Is and errors.As for everything the original
// chain did.
//
// It has no Unwrap method, deliberately. A formatter that walks a chain — this
// module's errors package prints every layer under %+v — would otherwise reach
// the original *url.Error and print its URL in full. Is and As are answered by
// methods instead, which both the standard library and this module's errors
// package consult:
//
//   - Is defers to the original chain, so a wrapper's sentinel and the
//     transport's cause both still match.
//   - As tries the redacted copies of the chain's *url.Errors first, so a
//     lookup for *url.Error, or for net.Error, which *url.Error satisfies,
//     gets a copy whose URL is redacted. Anything else is looked up in the
//     original chain.
//
// What it cannot reach is a wrapper's own state: errors.As into a caller's
// wrapper type hands back that wrapper as it was built, and if the wrapper
// formatted the URL into its message in some form other than the bare or %q
// form of the *url.Error's URL or the request's, that text is the wrapper's.
type redactedURLError struct {
	original error
	message  string
	copies   []*url.Error
}

func (e *redactedURLError) Error() string { return e.message }

// Is reports whether the original chain matches target.
func (e *redactedURLError) Is(target error) bool { return errors.Is(e.original, target) }

// As finds target in the redacted *url.Error copies, then in the original chain.
func (e *redactedURLError) As(target any) bool {
	for _, redacted := range e.copies {
		if errors.As(redacted, target) {
			return true
		}
	}

	return errors.As(e.original, target)
}
