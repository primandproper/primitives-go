package routing_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/encoding"
	"github.com/primandproper/primitives-go/v3/routing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// PropertyParams has a parameter of every kind, and is what a handler reports
// having been given. It is exported because binding cannot allocate an embedded
// pointer to an unexported type.
type PropertyParams struct {
	Count    *uint16  `query:"count"`
	Slug     string   `path:"slug"`
	Role     string   `header:"X-Role"`
	Session  string   `cookie:"sid"`
	Tags     []string `query:"tag"`
	IDs      []int    `query:"id"`
	Page     uint64   `path:"page"`
	Limit    int      `query:"limit"`
	Priority int8     `header:"X-Priority"`
}

// The input types the binding property runs over. Between them they reach a
// parameter field directly, through an embedded struct and through an embedded
// pointer, with and without a JSON name, and with and without a body to decode.
type (
	propertyEmbeddedInput struct {
		Name string `json:"name"`
		PropertyParams
	}

	propertyPointerInput struct {
		*PropertyParams
		Name string `json:"name"`
	}

	propertyParamsOnlyInput struct {
		PropertyParams
	}

	propertyJSONNamedInput struct {
		Count    *uint16  `json:"count"        query:"count"`
		Slug     string   `json:"slug"         path:"slug"`
		Role     string   `header:"X-Role"`
		Session  string   `cookie:"sid"`
		Name     string   `json:"name"`
		Tags     []string `json:"tag"          query:"tag"`
		IDs      []int    `json:"id"           query:"id"`
		Page     uint64   `json:"page"         path:"page"`
		Limit    int      `json:"limit"        query:"limit"`
		Priority int8     `header:"X-Priority"`
	}
)

func (in *propertyJSONNamedInput) params() *PropertyParams {
	return &PropertyParams{
		Count: in.Count, Slug: in.Slug, Role: in.Role, Session: in.Session, Tags: in.Tags,
		IDs: in.IDs, Page: in.Page, Limit: in.Limit, Priority: in.Priority,
	}
}

// propertyParamsGen draws parameters, zero values included. A request leaves out
// a zero one, since an empty value counts as absent.
func propertyParamsGen() *rapid.Generator[PropertyParams] {
	return rapid.Custom(func(t *rapid.T) PropertyParams {
		return PropertyParams{
			Count: rapid.Ptr(rapid.Uint16(), true).Draw(t, "count"),
			// A path parameter is required, so it is not empty, and a "." or ".."
			// segment is documented to be a 404.
			Slug: rapid.StringN(1, -1, -1).Filter(func(s string) bool { return s != "." && s != ".." }).Draw(t, "slug"),
			// Printable ASCII with no space at either end: a server trims those,
			// and other characters are not portable in a header.
			Role: rapid.StringMatching(`([!-~]([ -~]{0,8}[!-~])?)?`).Draw(t, "role"),
			// Characters a cookie holds without quoting.
			Session:  rapid.StringMatching(`[a-zA-Z0-9]{0,8}`).Draw(t, "session"),
			Tags:     rapid.SliceOfN(rapid.String(), 0, 4).Draw(t, "tags"),
			IDs:      rapid.SliceOfN(rapid.Int(), 0, 4).Draw(t, "ids"),
			Page:     rapid.Uint64().Draw(t, "page"),
			Limit:    rapid.Int().Draw(t, "limit"),
			Priority: rapid.Int8().Draw(t, "priority"),
		}
	})
}

// request carries p and body.
func (p *PropertyParams) request(ctx context.Context, body string) *http.Request {
	query := url.Values{"tag": p.Tags}

	if p.Count != nil {
		query.Set("count", strconv.FormatUint(uint64(*p.Count), 10))
	}

	if p.Limit != 0 {
		query.Set("limit", strconv.Itoa(p.Limit))
	}

	for _, id := range p.IDs {
		query.Add("id", strconv.Itoa(id))
	}

	target := "/things/" + url.PathEscape(p.Slug) + "/" + strconv.FormatUint(p.Page, 10) + "?" + query.Encode()

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(body))
	req.Header.Set(encoding.ContentTypeHeaderKey, "application/json")

	if p.Role != "" {
		req.Header.Set("X-Role", p.Role)
	}

	if p.Priority != 0 {
		req.Header.Set("X-Priority", strconv.Itoa(int(p.Priority)))
	}

	if p.Session != "" {
		req.AddCookie(&http.Cookie{Name: "sid", Value: p.Session})
	}

	return req
}

// bound is what a handler should be given for p: a repeated parameter loses its
// empty values, and is nil when there is nothing left.
func (p *PropertyParams) bound() *PropertyParams {
	bound := *p

	var tags []string
	for _, tag := range p.Tags {
		if tag != "" {
			tags = append(tags, tag)
		}
	}

	bound.Tags = tags

	if len(p.IDs) == 0 {
		bound.IDs = nil
	}

	return &bound
}

// asAny widens a generator, so that generators of different types can be mixed.
func asAny[T any](g *rapid.Generator[T]) *rapid.Generator[any] { return g.AsAny() }

// bodyField is a parameter field as a body names it, by its Go name or by the name it has on
// propertyJSONNamedInput, with values the field can hold.
type bodyField struct {
	values   *rapid.Generator[any]
	goName   string
	jsonName string
}

func propertyBodyFields() []*bodyField {
	return []*bodyField{
		{goName: "Count", jsonName: "count", values: asAny(rapid.Uint16())},
		{goName: "Slug", jsonName: "slug", values: asAny(rapid.String())},
		{goName: "Role", jsonName: "Role", values: asAny(rapid.String())},
		{goName: "Session", jsonName: "Session", values: asAny(rapid.String())},
		{goName: "Tags", jsonName: "tag", values: asAny(rapid.SliceOf(rapid.String()))},
		{goName: "IDs", jsonName: "id", values: asAny(rapid.SliceOf(rapid.Int()))},
		{goName: "Page", jsonName: "page", values: asAny(rapid.Uint64())},
		{goName: "Limit", jsonName: "limit", values: asAny(rapid.Int())},
		{goName: "Priority", jsonName: "Priority", values: asAny(rapid.Int8())},
	}
}

func goName(f *bodyField) string   { return f.goName }
func jsonName(f *bodyField) string { return f.jsonName }

// propertyAnyJSON draws a value of any JSON type.
func propertyAnyJSON() *rapid.Generator[any] {
	return rapid.OneOf(
		rapid.Just[any](nil),
		asAny(rapid.String()),
		asAny(rapid.Int()),
		asAny(rapid.Float64()),
		asAny(rapid.Bool()),
		asAny(rapid.SliceOfN(rapid.Int(), 0, 3)),
		asAny(rapid.MapOfN(rapid.String(), rapid.String(), 0, 3)),
	)
}

// drawBody draws a JSON object with the inputs' one body field and some that name
// parameter fields. Unless mistyped is set, those are values the field can hold,
// or null. It names no field that the input lacks, which the decoder is
// documented to refuse.
func drawBody(t *rapid.T, nameOf func(*bodyField) string, mistyped bool) string {
	object := map[string]any{"name": rapid.String().Draw(t, "name")}

	for _, field := range rapid.SliceOfN(rapid.SampledFrom(propertyBodyFields()), 0, 8).Draw(t, "body fields") {
		// The decoder matches a name in any case.
		name := nameOf(field)
		key := rapid.SampledFrom([]string{name, strings.ToLower(name), strings.ToUpper(name)}).Draw(t, "key")

		values := rapid.OneOf(field.values, field.values, rapid.Just[any](nil))
		if mistyped {
			values = propertyAnyJSON()
		}

		object[key] = values.Draw(t, "value")
	}

	encoded, err := json.Marshal(object)
	must.NoError(t, err)

	return string(encoded)
}

// parametersIgnoreBody posts generated requests to a route that takes an In, and
// requires the handler to be given their parameters and nothing else. paramsOf
// reads the parameters back out of an In.
func parametersIgnoreBody[In any](paramsOf func(*In) *PropertyParams) func(t *testing.T, nameOf func(*bodyField) string, mistyped bool) {
	return func(t *testing.T, nameOf func(*bodyField) string, mistyped bool) {
		t.Helper()

		var seen *PropertyParams

		r := buildTestRouter(t)
		routing.Post(r, "/things/{slug}/{page:uint64}", func(_ context.Context, in In) (routing.Empty, error) {
			seen = paramsOf(&in)

			return routing.Empty{}, nil
		})

		rapid.Check(t, func(t *rapid.T) {
			seen = nil

			params := propertyParamsGen().Draw(t, "params")
			body := drawBody(t, nameOf, mistyped)

			rec := httptest.NewRecorder()
			r.Handler().ServeHTTP(rec, params.request(t.Context(), body))

			must.NotNil(t, seen, must.Sprintf("the handler did not run: %d %s", rec.Code, rec.Body))
			test.Eq(t, params.bound(), seen, test.Sprintf("body %s", body))
		})
	}
}

// TestProperty_Binding_ParametersIgnoreTheBody holds a parameter field to its
// parameter, over a fixed set of input types.
func TestProperty_Binding_ParametersIgnoreTheBody(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		check  func(t *testing.T, nameOf func(*bodyField) string, mistyped bool)
		nameOf func(*bodyField) string
		// decodesBody is whether the input has a body field to decode into.
		decodesBody bool
	}{
		"an embedded struct": {
			check:       parametersIgnoreBody(func(in *propertyEmbeddedInput) *PropertyParams { return &in.PropertyParams }),
			nameOf:      goName,
			decodesBody: true,
		},
		"an embedded pointer": {
			check:       parametersIgnoreBody(func(in *propertyPointerInput) *PropertyParams { return in.PropertyParams }),
			nameOf:      goName,
			decodesBody: true,
		},
		"fields with JSON names": {
			check:       parametersIgnoreBody((*propertyJSONNamedInput).params),
			nameOf:      jsonName,
			decodesBody: true,
		},
		"an input without a body field": {
			check:  parametersIgnoreBody(func(in *propertyParamsOnlyInput) *PropertyParams { return &in.PropertyParams }),
			nameOf: goName,
		},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			tc.check(t, tc.nameOf, false)
		})

		T.Run(name+", given values of another type", func(t *testing.T) {
			t.Parallel()

			if tc.decodesBody {
				t.Skip("blocked by #290")
			}

			tc.check(t, tc.nameOf, true)
		})
	}
}
