// Package backenderr is how the search backends quote a response body in an error.
//
// Such an error is logged and recorded on a span, and its text is a remote server's:
// it can be any length, and it can repeat what was searched for, which is often a name
// or an email address.
package backenderr

import (
	"cmp"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/primandproper/primitives-go/v3/charset"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
)

const (
	// MaxBytes is the most text a backend's error quotes. It is enough to say what was
	// wrong, and is what httpclient.DefaultErrorBodyLimit allows too.
	MaxBytes = 512

	// minRedactedBytes is the shortest string Text looks for. A shorter one says little
	// about anyone, and is in most messages by accident.
	minRedactedBytes = 3

	redacted = "[redacted]"
)

// Text returns text without any of searched, and cut to MaxBytes. Each of searched is
// removed as it is, as JSON spells it and as a URL query does; a server that respells it
// any other way is not caught.
func Text(text string, searched ...string) string {
	var spellings []string
	for _, s := range searched {
		if len(s) < minRedactedBytes {
			continue
		}
		spellings = append(spellings, s, url.QueryEscape(s))
		if encoded, err := json.Marshal(s); err == nil {
			spellings = append(spellings, strings.Trim(string(encoded), `"`))
		}
	}

	// Longest first, so that one contained in another does not leave the rest of it.
	slices.SortFunc(spellings, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, s := range spellings {
		text = strings.ReplaceAll(text, s, redacted)
	}

	return charset.TruncateUTF8(strings.TrimSpace(text), MaxBytes)
}

// FilterStrings returns every string f compares a field with, for Text to remove. A
// filter that is zero or invalid has none, since neither is sent.
func FilterStrings(f searchfilter.Filter) []string {
	expr, err := f.Expression()
	if err != nil {
		return nil
	}

	return expressionStrings(expr)
}

func expressionStrings(expr *searchfilter.Expression) []string {
	var out []string
	for _, value := range expr.Values {
		if s, ok := value.(string); ok {
			out = append(out, s)
		}
	}
	for _, operand := range expr.Operands {
		out = append(out, expressionStrings(operand)...)
	}

	return out
}
