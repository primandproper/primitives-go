package limitername

import (
	"testing"

	"github.com/shoenig/test"
)

func TestValidate(T *testing.T) {
	T.Parallel()

	for _, name := range []string{"login", "api-v2", "billing.api_public"} {
		T.Run("accepts "+name, func(t *testing.T) {
			t.Parallel()

			test.NoError(t, Validate(name))
		})
	}

	for description, value := range map[string]any{
		"an empty name":        "",
		"a colon":              "login:ip",
		"a space":              "log in",
		"a trailing newline":   "login\n",
		"a no-break space":     "log\u00a0in",
		"only whitespace":      " ",
		"something not a name": 1,
	} {
		T.Run("rejects "+description, func(t *testing.T) {
			t.Parallel()

			test.Error(t, Validate(value))
		})
	}
}
