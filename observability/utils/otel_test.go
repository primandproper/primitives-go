package o11yutils

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestMustOtelResource(T *testing.T) {
	T.Parallel()

	T.Run("with service name", func(t *testing.T) {
		t.Parallel()
		res := MustOtelResource(context.Background(), "test-service")
		test.NotNil(t, res)
	})

	T.Run("without service name", func(t *testing.T) {
		t.Parallel()
		res := MustOtelResource(context.Background(), "")
		test.NotNil(t, res)
	})
}

func TestOtelResource_processAttributes(t *testing.T) {
	t.Parallel()

	res, err := OtelResource(t.Context(), "test-service")
	must.NoError(t, err)

	var got []string
	for _, attr := range res.Attributes() {
		if key := string(attr.Key); strings.HasPrefix(key, "process.") {
			got = append(got, key)
		}
	}
	slices.Sort(got)

	// The whole set, so that anything the SDK adds has to be chosen: the command line,
	// the owner and the executable's path are left out on purpose.
	test.Eq(t, []string{
		"process.executable.name",
		"process.pid",
		"process.runtime.description",
		"process.runtime.name",
		"process.runtime.version",
	}, got)
}
