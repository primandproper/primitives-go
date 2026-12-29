//go:build goexperiment.jsonv2

package routing

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/primandproper/primitives-go/v3/encoding"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type (
	bodyShapeStreamDecoding struct {
		Name string
		Page int `query:"page"`
	}

	bodyShapeEmbedsStreamDecoding struct {
		Other string
		bodyShapeStreamDecoding
	}
)

// UnmarshalJSONFrom is the only method through which this type decodes itself.
func (b *bodyShapeStreamDecoding) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	value, err := d.ReadValue()
	b.Name = string(value)

	return err
}

func Test_bindPlan_decodeBody_unmarshalerFrom(T *testing.T) {
	T.Parallel()

	const body = `{"anything":1}`

	T.Run("leaves an input that decodes itself to do so", func(t *testing.T) {
		t.Parallel()

		in, plan, err := decodeForTest[bodyShapeStreamDecoding](t, encoding.ContentTypeJSON, body)
		must.NoError(t, err)
		test.Nil(t, plan.body)
		test.EqOp(t, bodyShapeStreamDecoding{Name: body}, in)
	})

	T.Run("leaves an input that embeds a type that decodes itself to do so", func(t *testing.T) {
		t.Parallel()

		in, plan, err := decodeForTest[bodyShapeEmbedsStreamDecoding](t, encoding.ContentTypeJSON, body)
		must.NoError(t, err)
		test.Nil(t, plan.body)
		test.EqOp(t, body, in.Name)
	})
}
