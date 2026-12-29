package pusher

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/notifications/async"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"

	pushersdk "github.com/pusher/pusher-http-go/v5"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type mockPusherClient struct {
	triggerFn func(channel, eventName string, data any) error
}

func (m *mockPusherClient) Trigger(channel, eventName string, data any) error {
	return m.triggerFn(channel, eventName, data)
}

func TestNewNotifier(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(&Config{
			AppID:   "123",
			Key:     "key",
			Secret:  "secret",
			Cluster: "us2",
		})
		must.NoError(t, err)
		must.NotNil(t, n)
	})

	T.Run("uses https unless told otherwise", func(t *testing.T) {
		t.Parallel()

		for insecure, scheme := range map[bool]string{false: "https", true: "http"} {
			n, err := NewNotifier(&Config{
				AppID:    "123",
				Key:      "key",
				Secret:   "secret",
				Cluster:  "us2",
				Insecure: insecure,
			})
			must.NoError(t, err)

			var schemes []string
			client, ok := n.client.(*pushersdk.Client)
			must.True(t, ok)
			client.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				schemes = append(schemes, req.URL.Scheme)

				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})}

			must.NoError(t, n.Publish(t.Context(), "my-channel", &async.Event{Type: "greeting", Data: json.RawMessage(`{}`)}))
			test.Eq(t, []string{scheme}, schemes)
		}
	})

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(nil)
		test.Error(t, err)
		test.Nil(t, n)
	})
}

// newRecordingNotifier builds a Notifier with a RecordingObserver swapped in, so a
// test can both drive Publish and assert which fields it observed.
func newRecordingNotifier(t *testing.T, client PusherClient) (*Notifier, *observability.RecordingObserver) {
	t.Helper()

	mp := metricsnoop.NewMetricsProvider()
	sendCounter, _ := mp.NewInt64Counter("test_sends")
	errorCounter, _ := mp.NewInt64Counter("test_errors")

	obs := observability.NewRecordingObserver()
	n := &Notifier{
		o11y:         obs,
		sendCounter:  sendCounter,
		errorCounter: errorCounter,
		client:       client,
	}

	return n, obs
}

func TestNotifier_Publish(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		var capturedChannel, capturedEvent string
		n, obs := newRecordingNotifier(t, &mockPusherClient{
			triggerFn: func(channel, eventName string, data any) error {
				capturedChannel = channel
				capturedEvent = eventName
				return nil
			},
		})

		err := n.Publish(t.Context(), "my-channel", &async.Event{
			Type: "greeting",
			Data: json.RawMessage(`{"hello":"world"}`),
		})
		test.NoError(t, err)
		test.EqOp(t, "my-channel", capturedChannel)
		test.EqOp(t, "greeting", capturedEvent)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.ChannelKey:   "my-channel",
			keys.EventTypeKey: "greeting",
		})
	})

	T.Run("trigger error", func(t *testing.T) {
		t.Parallel()

		n, obs := newRecordingNotifier(t, &mockPusherClient{
			triggerFn: func(string, string, any) error {
				return errors.New("pusher API error")
			},
		})

		err := n.Publish(t.Context(), "my-channel", &async.Event{
			Type: "test",
		})
		test.Error(t, err)

		// Even though the publish failed, the values must still have been observed,
		// and the failure itself recorded on the operation.
		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.ChannelKey:   "my-channel",
			keys.EventTypeKey: "test",
		})
		must.SliceLen(t, 1, op.Errors)
	})
}

func TestNotifier_Close(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		n := &Notifier{
			o11y: observability.NewRecordingObserver(),
		}

		test.NoError(t, n.Close())
	})
}
