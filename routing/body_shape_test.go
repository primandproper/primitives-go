package routing

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/encoding"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type (
	bodyShapeInput struct {
		Count *uint16 `json:"count" query:"count"`
		Name  string  `json:"name"`
	}

	bodyShapeID string

	bodyShapeNested struct {
		City string `json:"city"`
	}

	// BodyShapeEmbedded is exported because decoding cannot allocate an embedded
	// pointer to an unexported type.
	BodyShapeEmbedded struct {
		Role  string `header:"X-Role"`
		Title string `json:"title"`
	}

	bodyShapeBase struct {
		Note  string `json:"note"`
		Limit int    `query:"limit"`
	}

	bodyShapeEverything struct {
		*BodyShapeEmbedded
		Nested *bodyShapeNested `json:"nested"`
		bodyShapeID
		secret string
		bodyShapeBase
		Tags []string `json:"tags"`
		Page int      `json:"page" query:"page"`
	}

	bodyShapeSelfDecoding struct {
		Name string
		Page int `query:"page"`
	}

	bodyShapeEmbedsSelfDecoding struct {
		Other string
		bodyShapeSelfDecoding
	}

	bodyShapeUnexportedPointer struct {
		*bodyShapeBase
		Page int `query:"page"`
	}

	bodyShapeNameTaken struct {
		BodyShapeBase string
		bodyShapeBase
	}
)

func (b *bodyShapeSelfDecoding) UnmarshalJSON(data []byte) error {
	b.Page = 99

	return json.Unmarshal(data, &b.Name)
}

// ValidateWithContext stands for the methods an input may have: StructOf cannot
// embed a type with any.
func (*BodyShapeEmbedded) ValidateWithContext() error { return nil }

// decodeForTest decodes body through the plan of a POST route taking an In.
func decodeForTest[In any](t *testing.T, ct encoding.ContentType, body string) (In, *bindPlan, error) {
	t.Helper()

	var in In

	plan := newBindPlan[In](nil, http.MethodPost)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
	enc := encoding.NewServerEncoderDecoder(ct)

	err := plan.decodeBody(reflect.ValueOf(&in).Elem(), func(v any) error {
		return enc.DecodeRequest(t.Context(), req, v)
	})

	return in, plan, err
}

func Test_bindPlan_decodeBody(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		contentType encoding.ContentType
		body        string
	}{
		// The case TestProperty_Binding_ParametersIgnoreTheBody shrank to.
		"JSON":              {contentType: encoding.ContentTypeJSON, body: `{"name": "a", "count": ""}`},
		"JSON, right type":  {contentType: encoding.ContentTypeJSON, body: `{"name": "a", "count": 1}`},
		"JSON, null":        {contentType: encoding.ContentTypeJSON, body: `{"name": "a", "count": null}`},
		"JSON, other case":  {contentType: encoding.ContentTypeJSON, body: `{"name": "a", "COUNT": [{}]}`},
		"XML":               {contentType: encoding.ContentTypeXML, body: `<in><Count>x<y>z</y></Count><Name>a</Name></in>`},
		"YAML":              {contentType: encoding.ContentTypeYAML, body: "count: {x: [y]}\nname: a\n"},
		"TOML":              {contentType: encoding.ContentTypeTOML, body: "count = \"x\"\nname = \"a\"\n"},
		"TOML, given table": {contentType: encoding.ContentTypeTOML, body: "name = \"a\"\n[count]\nx = 1\n"},
		"CBOR":              {contentType: encoding.ContentTypeCBOR, body: "\xa2\x65count\x61x\x64name\x61a"},
	} {
		T.Run("ignores a parameter field in "+name, func(t *testing.T) {
			t.Parallel()

			in, _, err := decodeForTest[bodyShapeInput](t, tc.contentType, tc.body)
			must.NoError(t, err)
			test.EqOp(t, "a", in.Name)
			test.Nil(t, in.Count)
		})
	}

	for name, body := range map[string]string{
		"an unknown field":                   `{"name": "a", "other": 1}`,
		"a body field of another type":       `{"name": 1}`,
		"a malformed parameter field":        `{"name": "a", "count": nope}`,
		"data after the value":               `{"name": "a"} {}`,
		"a body that is not an object":       `[]`,
		"a truncated value for a parameter":  `{"name": "a", "count": [1`,
		"an unknown field beside parameters": `{"count": "", "countt": ""}`,
	} {
		T.Run("still refuses "+name, func(t *testing.T) {
			t.Parallel()

			in, _, err := decodeForTest[bodyShapeInput](t, encoding.ContentTypeJSON, body)
			test.Error(t, err)
			test.Eq(t, bodyShapeInput{}, in)
		})
	}

	T.Run("sets every body field", func(t *testing.T) {
		t.Parallel()

		in, plan, err := decodeForTest[bodyShapeEverything](t, encoding.ContentTypeJSON, `{
			"title": "t", "Role": 1, "nested": {"city": "c"}, "note": "n", "Limit": "x", "tags": ["a"], "page": {}
		}`)
		must.NoError(t, err)
		must.NotNil(t, plan.body)
		must.NotNil(t, in.BodyShapeEmbedded)
		test.Eq(t, BodyShapeEmbedded{Title: "t"}, *in.BodyShapeEmbedded)
		test.Eq(t, &bodyShapeNested{City: "c"}, in.Nested)
		test.EqOp(t, bodyShapeBase{Note: "n"}, in.bodyShapeBase)
		test.Eq(t, []string{"a"}, in.Tags)
		test.EqOp(t, 0, in.Page)
		test.EqOp(t, "", in.secret)
		test.EqOp(t, "", in.bodyShapeID)
	})

	T.Run("leaves an embedded pointer the body does not reach nil", func(t *testing.T) {
		t.Parallel()

		in, _, err := decodeForTest[bodyShapeEverything](t, encoding.ContentTypeJSON, `{"tags": []}`)
		must.NoError(t, err)
		test.Nil(t, in.BodyShapeEmbedded)
	})

	T.Run("takes a pointer input", func(t *testing.T) {
		t.Parallel()

		in, plan, err := decodeForTest[*bodyShapeInput](t, encoding.ContentTypeJSON, `{"name": "a", "count": ""}`)
		must.NoError(t, err)
		must.NotNil(t, plan.body)
		test.Eq(t, &bodyShapeInput{Name: "a"}, in)

		in, _, err = decodeForTest[*bodyShapeInput](t, encoding.ContentTypeJSON, `null`)
		must.NoError(t, err)
		test.Nil(t, in)
	})

	T.Run("leaves an input that decodes itself to do so", func(t *testing.T) {
		t.Parallel()

		in, plan, err := decodeForTest[bodyShapeSelfDecoding](t, encoding.ContentTypeJSON, `"a"`)
		must.NoError(t, err)
		test.Nil(t, plan.body)
		test.EqOp(t, bodyShapeSelfDecoding{Name: "a"}, in)
	})
}

func Test_newBodyShape_unsupported(T *testing.T) {
	T.Parallel()

	for name, typ := range map[string]reflect.Type{
		"a type that decodes itself":                    reflect.TypeFor[bodyShapeSelfDecoding](),
		"an embedded type that decodes itself":          reflect.TypeFor[bodyShapeEmbedsSelfDecoding](),
		"an embedded pointer to an unexported type":     reflect.TypeFor[bodyShapeUnexportedPointer](),
		"an embedded type whose exported name is taken": reflect.TypeFor[bodyShapeNameTaken](),
		"a pointer to a pointer":                        reflect.TypeFor[**bodyShapeInput](),
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			test.Nil(t, newBodyShape(typ))
		})
	}
}
