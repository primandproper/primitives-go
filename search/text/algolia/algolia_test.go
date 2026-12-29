package algolia

import (
	"net/http"
	"testing"
	"time"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type example struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func TestNewIndexManager(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		im, err := NewIndexManager[example](&Config{}, "test", cbnoop.NewCircuitBreaker())
		test.NoError(t, err)
		test.NotNil(t, im)
	})

	T.Run("with timeout configured", func(t *testing.T) {
		t.Parallel()

		im, err := NewIndexManager[example](&Config{Timeout: config.Duration(5 * time.Second)}, "test", cbnoop.NewCircuitBreaker())
		test.NoError(t, err)
		test.NotNil(t, im)
	})

	T.Run("with nil config", func(t *testing.T) {
		t.Parallel()

		im, err := NewIndexManager[example](nil, "test", cbnoop.NewCircuitBreaker())
		test.Error(t, err)
		test.Nil(t, im)
	})
}

func TestNewIndexManager_NilCircuitBreaker(t *testing.T) {
	t.Parallel()

	im, err := NewIndexManager[example](&Config{AppID: "fake", APIKey: "fake"}, "test", nil)
	must.NoError(t, err)

	served, _ := buildTestIndexManagerWithMockServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, writeErr := w.Write([]byte(`{"taskID": 1, "objectID": "id"}`))
		test.NoError(t, writeErr)
	}), nil)
	im.client = served.client

	test.NoError(t, im.Index(t.Context(), "id", &example{ID: "id"}))
}
