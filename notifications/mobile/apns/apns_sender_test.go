package apns

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/notifications/mobile"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/sideshow/apns2"
	"go.opentelemetry.io/otel/metric"
)

const validDeviceToken = "a1b2c3d4e5f67890a1b2c3d4e5f67890a1b2c3d4e5f67890a1b2c3d4e5f67890"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func createTestSenderWithTransport(t *testing.T, fn roundTripFunc) (*Sender, *observability.RecordingObserver) {
	t.Helper()

	p8Path := createTestP8File(t)
	cfg := &Config{
		AuthKeyPath: p8Path,
		KeyID:       "KEY123",
		TeamID:      "TEAM123",
		BundleID:    "com.example.app",
		Environment: EnvironmentSandbox,
	}
	sender, err := NewSender(t.Context(), cfg)
	must.NoError(t, err)

	sender.client.HTTPClient = &http.Client{Transport: fn}
	sender.client.Host = "https://test.example.com"

	obs := observability.NewRecordingObserver()
	sender.o11y = obs

	return sender, obs
}

func createTestP8File(t *testing.T) string {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must.NoError(t, err)

	keyBytes, err := x509.MarshalPKCS8PrivateKey(key)
	must.NoError(t, err)

	block := &pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: keyBytes,
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "AuthKey.p8")
	must.NoError(t, os.WriteFile(path, pem.EncodeToMemory(block), 0o600))
	return path
}

func TestNewSender(T *testing.T) {
	T.Parallel()

	T.Run("with nil config", func(t *testing.T) {
		t.Parallel()

		sender, err := NewSender(t.Context(), nil)
		test.Nil(t, sender)
		test.Error(t, err)
		test.ErrorIs(t, err, errors.ErrNilInputParameter)
	})

	T.Run("with empty auth key path", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			KeyID:       "KEY123",
			TeamID:      "TEAM123",
			BundleID:    "com.example.app",
			Environment: EnvironmentSandbox,
		}
		sender, err := NewSender(t.Context(), cfg)
		test.Nil(t, sender)
		test.Error(t, err)
		test.StrContains(t, err.Error(), "authKeyPath: cannot be blank")
	})

	T.Run("with empty key ID", func(t *testing.T) {
		t.Parallel()

		p8Path := createTestP8File(t)
		cfg := &Config{
			AuthKeyPath: p8Path,
			TeamID:      "TEAM123",
			BundleID:    "com.example.app",
			Environment: EnvironmentSandbox,
		}
		sender, err := NewSender(t.Context(), cfg)
		test.Nil(t, sender)
		test.Error(t, err)
		test.StrContains(t, err.Error(), "keyID: cannot be blank")
	})

	T.Run("with non-existent auth key file", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			AuthKeyPath: filepath.Join(t.TempDir(), "nonexistent.p8"),
			KeyID:       "KEY123",
			TeamID:      "TEAM123",
			BundleID:    "com.example.app",
			Environment: EnvironmentSandbox,
		}
		sender, err := NewSender(t.Context(), cfg)
		test.Nil(t, sender)
		test.Error(t, err)
		test.StrContains(t, err.Error(), "loading auth key")
	})

	T.Run("with empty team ID", func(t *testing.T) {
		t.Parallel()

		p8Path := createTestP8File(t)
		cfg := &Config{
			AuthKeyPath: p8Path,
			KeyID:       "KEY123",
			BundleID:    "com.example.app",
			Environment: EnvironmentSandbox,
		}
		sender, err := NewSender(t.Context(), cfg)
		test.Nil(t, sender)
		test.Error(t, err)
		test.StrContains(t, err.Error(), "teamID: cannot be blank")
	})

	T.Run("with empty bundle ID", func(t *testing.T) {
		t.Parallel()

		p8Path := createTestP8File(t)
		cfg := &Config{
			AuthKeyPath: p8Path,
			KeyID:       "KEY123",
			TeamID:      "TEAM123",
		}
		sender, err := NewSender(t.Context(), cfg)
		test.Nil(t, sender)
		test.Error(t, err)
		test.StrContains(t, err.Error(), "bundleID: cannot be blank")
	})

	T.Run("with valid config", func(t *testing.T) {
		t.Parallel()

		p8Path := createTestP8File(t)
		cfg := &Config{
			AuthKeyPath: p8Path,
			KeyID:       "KEY123",
			TeamID:      "TEAM123",
			BundleID:    "com.example.app",
			Environment: EnvironmentSandbox,
		}
		sender, err := NewSender(t.Context(), cfg)
		must.NoError(t, err)
		must.NotNil(t, sender)
		test.EqOp(t, "com.example.app", sender.topic)
	})

	T.Run("with production config", func(t *testing.T) {
		t.Parallel()

		p8Path := createTestP8File(t)
		cfg := &Config{
			AuthKeyPath: p8Path,
			KeyID:       "KEY123",
			TeamID:      "TEAM123",
			BundleID:    "com.example.app",
			Environment: EnvironmentProduction,
		}
		sender, err := NewSender(t.Context(), cfg)
		must.NoError(t, err)
		must.NotNil(t, sender)
		test.EqOp(t, "com.example.app", sender.topic)
	})

	T.Run("environment selects the gateway", func(t *testing.T) {
		t.Parallel()

		p8Path := createTestP8File(t)

		for environment, host := range map[string]string{
			EnvironmentProduction: apns2.HostProduction,
			EnvironmentSandbox:    apns2.HostDevelopment,
		} {
			sender, err := NewSender(t.Context(), &Config{
				AuthKeyPath: p8Path,
				KeyID:       "KEY123",
				TeamID:      "TEAM123",
				BundleID:    "com.example.app",
				Environment: environment,
			})
			must.NoError(t, err)
			test.EqOp(t, host, sender.client.Host, test.Sprintf("%q", environment))
		}
	})

	T.Run("with a missing or unknown environment", func(t *testing.T) {
		t.Parallel()

		p8Path := createTestP8File(t)

		for environment, message := range map[string]string{
			"":     "environment: cannot be blank",
			"prod": "environment: must be a valid value",
		} {
			sender, err := NewSender(t.Context(), &Config{
				AuthKeyPath: p8Path,
				KeyID:       "KEY123",
				TeamID:      "TEAM123",
				BundleID:    "com.example.app",
				Environment: environment,
			})
			test.Nil(t, sender)
			must.Error(t, err)
			test.StrContains(t, err.Error(), message)
		}
	})

	T.Run("with send counter creation error", func(t *testing.T) {
		t.Parallel()

		p8Path := createTestP8File(t)
		cfg := &Config{
			AuthKeyPath: p8Path,
			KeyID:       "KEY123",
			TeamID:      "TEAM123",
			BundleID:    "com.example.app",
			Environment: EnvironmentSandbox,
		}

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, o11yName+"_sends", counterName)
				return (*metrics.Int64CounterImpl)(nil), errors.New("counter error")
			},
		}

		sender, err := NewSender(t.Context(), cfg, WithMetricsProvider(mp))
		test.Nil(t, sender)
		must.Error(t, err)
		test.StrContains(t, err.Error(), "creating send counter")

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})

	T.Run("with error counter creation error", func(t *testing.T) {
		t.Parallel()

		p8Path := createTestP8File(t)
		cfg := &Config{
			AuthKeyPath: p8Path,
			KeyID:       "KEY123",
			TeamID:      "TEAM123",
			BundleID:    "com.example.app",
			Environment: EnvironmentSandbox,
		}

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				switch counterName {
				case o11yName + "_sends":
					return (*metrics.Int64CounterImpl)(nil), nil
				case o11yName + "_errors":
					return (*metrics.Int64CounterImpl)(nil), errors.New("counter error")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", counterName)
				return nil, nil
			},
		}

		sender, err := NewSender(t.Context(), cfg, WithMetricsProvider(mp))
		test.Nil(t, sender)
		must.Error(t, err)
		test.StrContains(t, err.Error(), "creating error counter")

		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
	})

	T.Run("with token mismatch counter creation error", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			AuthKeyPath: createTestP8File(t),
			KeyID:       "KEY123",
			TeamID:      "TEAM123",
			BundleID:    "com.example.app",
			Environment: EnvironmentSandbox,
		}

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				if counterName == o11yName+"_token_mismatches" {
					return (*metrics.Int64CounterImpl)(nil), errors.New("counter error")
				}
				return (*metrics.Int64CounterImpl)(nil), nil
			},
		}

		sender, err := NewSender(t.Context(), cfg, WithMetricsProvider(mp))
		test.Nil(t, sender)
		must.Error(t, err)
		test.StrContains(t, err.Error(), "creating token mismatch counter")

		test.SliceLen(t, 3, mp.NewInt64CounterCalls())
	})
}

func TestSender_Send(T *testing.T) {
	T.Parallel()

	ctx := T.Context()

	T.Run("successful push", func(t *testing.T) {
		t.Parallel()

		sender, obs := createTestSenderWithTransport(t, func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Apns-Id": {"test-apns-id"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		})

		err := sender.Send(ctx, validDeviceToken, &mobile.Message{Title: "title", Body: "body"})
		test.NoError(t, err)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.NotificationTitleLengthKey: len("title"),
		})
	})

	T.Run("successful push with badge count", func(t *testing.T) {
		t.Parallel()

		sender, _ := createTestSenderWithTransport(t, func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Apns-Id": {"test-apns-id"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		})

		badge := 5
		err := sender.Send(ctx, validDeviceToken, &mobile.Message{Title: "title", Body: "body", Badge: &badge})
		test.NoError(t, err)
	})

	T.Run("push returns transport error", func(t *testing.T) {
		t.Parallel()

		sender, _ := createTestSenderWithTransport(t, func(_ *http.Request) (*http.Response, error) {
			return nil, errors.New("transport error")
		})

		err := sender.Send(ctx, validDeviceToken, &mobile.Message{Title: "title", Body: "body"})
		must.Error(t, err)
		test.StrContains(t, err.Error(), "push failed")
	})

	T.Run("push returns non-sent response", func(t *testing.T) {
		t.Parallel()

		sender, obs := createTestSenderWithTransport(t, func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Apns-Id": {"test-apns-id"}},
				Body:       io.NopCloser(strings.NewReader(`{"reason":"BadDeviceToken"}`)),
			}, nil
		})

		err := sender.Send(ctx, validDeviceToken, &mobile.Message{Title: "title", Body: "body"})
		must.Error(t, err)
		test.StrContains(t, err.Error(), "BadDeviceToken")

		// Even though the push failed, the values must still have been observed,
		// and the failure itself recorded on the operation.
		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.NotificationTitleLengthKey: len("title"),
			keys.ReasonKey:                  "BadDeviceToken",
			"statusCode":                    http.StatusBadRequest,
		})
		must.SliceLen(t, 1, op.Errors)
	})
}

func TestSender_Send_rejectsInvalidDeviceToken(T *testing.T) {
	T.Parallel()

	p8Path := createTestP8File(T)
	cfg := &Config{
		AuthKeyPath: p8Path,
		KeyID:       "KEY123",
		TeamID:      "TEAM123",
		BundleID:    "com.example.app",
		Environment: EnvironmentSandbox,
	}
	sender, err := NewSender(T.Context(), cfg)
	must.NoError(T, err)

	ctx := T.Context()

	T.Run("rejects binary/garbage token", func(t *testing.T) {
		t.Parallel()
		// Simulates decrypted garbage (e.g. wrong key or corrupted data)
		invalidToken := "x\x89\xbf\x1f\xa0\x93\x12\xf5"
		sendErr := sender.Send(ctx, invalidToken, &mobile.Message{Title: "title", Body: "body"})
		must.Error(t, sendErr)
		test.StrContains(t, sendErr.Error(), "invalid device token format")
	})

	T.Run("rejects token with control characters", func(t *testing.T) {
		t.Parallel()
		invalidToken := "a1b2c3d4e5f6789012345678901234567890abcdef1234567890abcdef12345\t"
		sendErr := sender.Send(ctx, invalidToken, &mobile.Message{Title: "title", Body: "body"})
		must.Error(t, sendErr)
		test.StrContains(t, sendErr.Error(), "invalid device token format")
	})

	T.Run("rejects too short token", func(t *testing.T) {
		t.Parallel()
		sendErr := sender.Send(ctx, "abc123", &mobile.Message{Title: "title", Body: "body"})
		must.Error(t, sendErr)
		test.StrContains(t, sendErr.Error(), "invalid device token format")
	})
}

// TestSender_Send_KeepsTitleOutOfTelemetry covers a title a user wrote: only its
// length may reach a span or a log line, whichever way the send goes.
func TestSender_Send_KeepsTitleOutOfTelemetry(T *testing.T) {
	T.Parallel()

	const title = "Alice sent you a message: hello"

	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		T.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			sender, obs := createTestSenderWithTransport(t, func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: status,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{}`)),
				}, nil
			})

			badge := 1
			err := sender.Send(t.Context(), validDeviceToken, &mobile.Message{Title: title, Body: "body", Badge: &badge})
			test.EqOp(t, status == http.StatusOK, err == nil)
			if err != nil {
				test.StrNotContains(t, err.Error(), title)
			}

			obs.ObservedOperationWithData(t, map[string]any{keys.NotificationTitleLengthKey: len(title)})
			for _, seen := range obs.Stream() {
				test.StrNotContains(t, fmt.Sprint(seen.Value), title)
			}
		})
	}
}

func TestSender_Send_NilMessage(t *testing.T) {
	t.Parallel()

	sender, _ := createTestSenderWithTransport(t, func(*http.Request) (*http.Response, error) {
		return nil, errors.New("nothing should be sent")
	})

	test.ErrorIs(t, sender.Send(t.Context(), validDeviceToken, nil), errors.ErrNilInputParameter)
}

func TestSender_Send_Request(T *testing.T) {
	T.Parallel()

	send := func(t *testing.T, msg *mobile.Message) (body map[string]any, header http.Header, err error) {
		t.Helper()

		sender, _ := createTestSenderWithTransport(t, func(req *http.Request) (*http.Response, error) {
			header = req.Header
			if decodeErr := json.NewDecoder(req.Body).Decode(&body); decodeErr != nil {
				return nil, decodeErr
			}

			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
		})

		err = sender.Send(t.Context(), validDeviceToken, msg)

		return body, header, err
	}

	T.Run("every field", func(t *testing.T) {
		t.Parallel()

		badge := 5
		before := time.Now()
		body, header, err := send(t, &mobile.Message{
			Title:       "title",
			Body:        "body",
			Data:        map[string]string{"link": "app://inbox/1"},
			Badge:       &badge,
			CollapseKey: "inbox",
			TTL:         time.Hour,
			Sound:       "chime.caf",
		})
		after := time.Now()
		must.NoError(t, err)

		test.Eq(t, map[string]any{
			"aps": map[string]any{
				"alert": map[string]any{"title": "title", "body": "body"},
				"badge": float64(badge),
				"sound": "chime.caf",
			},
			"link": "app://inbox/1",
		}, body)
		test.EqOp(t, "inbox", header.Get("apns-collapse-id"))

		expiration, err := strconv.ParseInt(header.Get("apns-expiration"), 10, 64)
		must.NoError(t, err)
		test.Between(t, before.Add(time.Hour).Unix(), expiration, after.Add(time.Hour).Unix())
	})

	T.Run("unset fields are not sent", func(t *testing.T) {
		t.Parallel()

		body, header, err := send(t, &mobile.Message{Title: "title", Body: "body"})
		must.NoError(t, err)
		test.Eq(t, map[string]any{
			"aps": map[string]any{"alert": map[string]any{"title": "title", "body": "body"}},
		}, body)
		test.EqOp(t, "", header.Get("apns-collapse-id"))
		test.EqOp(t, "", header.Get("apns-expiration"))
	})

	T.Run("refuses what it cannot carry", func(t *testing.T) {
		t.Parallel()

		for want, msg := range map[string]*mobile.Message{
			"TTL must not be negative": {Title: "title", TTL: -time.Second},
			"reserved by Apple":        {Title: "title", Data: map[string]string{"aps": "x"}},
		} {
			body, _, err := send(t, msg)
			must.Error(t, err)
			test.StrContains(t, err.Error(), want)
			test.MapEmpty(t, body)
		}
	})
}
