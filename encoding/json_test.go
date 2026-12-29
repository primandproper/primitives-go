package encoding

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shoenig/test"
)

// TestJSONStrictness states the answer each JSON entry point gives.
func TestJSONStrictness(T *testing.T) {
	T.Parallel()

	paths := []struct {
		decode               func(t *testing.T, data string, dest any) error
		name                 string
		acceptsUnknownFields bool
	}{
		{name: "DecodeRequest", decode: func(t *testing.T, data string, dest any) error {
			t.Helper()

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(data))

			return NewServerEncoderDecoder(ContentTypeJSON).DecodeRequest(t.Context(), req, dest)
		}},
		{name: "DecodeJSON", decode: func(t *testing.T, data string, dest any) error {
			t.Helper()

			return DecodeJSON([]byte(data), dest)
		}},
		{name: "Unmarshal", acceptsUnknownFields: true, decode: func(t *testing.T, data string, dest any) error {
			t.Helper()

			return NewClientEncoder(ContentTypeJSON).Unmarshal(t.Context(), []byte(data), dest)
		}},
	}

	for _, path := range paths {
		T.Run(path.name, func(t *testing.T) {
			t.Parallel()

			t.Run("unknown field", func(t *testing.T) {
				t.Parallel()

				var dest example
				err := path.decode(t, `{"name":"name","extra":1}`, &dest)

				if path.acceptsUnknownFields {
					test.NoError(t, err)
					test.EqOp(t, "name", dest.Name)
				} else {
					test.ErrorContains(t, err, "unknown field")
				}
			})

			for _, trailing := range []string{`{"name":"other"}`, `garbage`, `}`, `,`, `1`} {
				t.Run("trailing "+trailing, func(t *testing.T) {
					t.Parallel()

					var dest example
					test.ErrorIs(t, path.decode(t, `{"name":"name"} `+trailing, &dest), errTrailingJSON)
				})
			}

			t.Run("trailing whitespace", func(t *testing.T) {
				t.Parallel()

				var dest example
				test.NoError(t, path.decode(t, "{\"name\":\"name\"} \r\n\t", &dest))
				test.EqOp(t, "name", dest.Name)
			})

			t.Run("empty input", func(t *testing.T) {
				t.Parallel()

				var dest example
				test.Error(t, path.decode(t, "", &dest))
			})
		})
	}
}
