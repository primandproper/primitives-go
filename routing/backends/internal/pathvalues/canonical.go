package pathvalues

import (
	"fmt"
	"net/url"
	"strings"
)

// reserved are the bytes Canonical leaves escaped in text: the separator, the
// escape itself, and the characters the routers read as pattern syntax. The
// colon is syntax to only some of them, so httpmw.ColonPath adds it for those.
const reserved = "/%*{}"

// Canonical rewrites an escaped request path so that every way of escaping the
// same path comes out the same: each segment is decoded, except that the bytes
// in reserved are escaped.
//
// A router that compares text needs this to find fixed text that a request has
// to escape. "/café/{id}" is requested as "/caf%C3%A9/x", which is not the text
// that was registered, and could as well have been sent as "/caf%c3%a9/x".
// net/http's ServeMux decodes each segment as it matches; the others match a
// Canonical path against a CanonicalPattern instead.
//
// What a router captures from the result is still an escaped segment, and Decode
// gives its value.
func Canonical(escapedPath string) string {
	return canonical(escapedPath, "/")
}

// CanonicalPattern puts the fixed text of a route pattern in the form Canonical
// gives a request path. As with ServeMux, the text may be registered escaped or
// not. Placeholders, and a "*" catch-all, are left as they are.
func CanonicalPattern(pattern string) string {
	var (
		out   strings.Builder
		depth int
		start int
	)

	for i := range len(pattern) {
		switch pattern[i] {
		case '{':
			if depth == 0 {
				out.WriteString(canonical(pattern[start:i], "/*"))
				start = i
			}

			depth++
		case '}':
			if depth == 0 {
				continue
			}

			depth--
			if depth == 0 {
				out.WriteString(pattern[start : i+1])
				start = i + 1
			}
		}
	}

	if depth > 0 {
		// An unclosed placeholder, for the router to reject.
		out.WriteString(pattern[start:])
	} else {
		out.WriteString(canonical(pattern[start:], "/*"))
	}

	return out.String()
}

// canonical is Canonical, leaving the bytes in verbatim as they are when they
// arrived unescaped.
func canonical(text, verbatim string) string {
	var out strings.Builder

	out.Grow(len(text))

	for i := 0; i < len(text); i++ {
		c := text[i]

		if strings.IndexByte(verbatim, c) >= 0 {
			out.WriteByte(c)

			continue
		}

		if c == '%' && i+2 < len(text) {
			if decoded, err := url.PathUnescape(text[i : i+3]); err == nil {
				c = decoded[0]
				i += 2
			}
		}

		if strings.IndexByte(reserved, c) >= 0 {
			fmt.Fprintf(&out, "%%%02X", c)
		} else {
			out.WriteByte(c)
		}
	}

	return out.String()
}
