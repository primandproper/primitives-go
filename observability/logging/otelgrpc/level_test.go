package otelgrpc

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/logging"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/sdk/log"
)

// recordingExporter keeps the message of every record it is given.
type recordingExporter struct {
	messages []string
	mu       sync.Mutex
}

func (e *recordingExporter) Export(_ context.Context, records []log.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	for i := range records {
		e.messages = append(e.messages, records[i].Body().AsString())
	}

	return nil
}

func (e *recordingExporter) Shutdown(context.Context) error { return nil }

func (e *recordingExporter) ForceFlush(context.Context) error { return nil }

func TestLogger_exportsOnlyTheConfiguredLevel(T *testing.T) {
	T.Parallel()

	all := []string{"debug", "info", "warn", "error"}

	for _, tc := range []struct {
		level logging.Level
		want  []string
	}{
		{level: logging.DebugLevel, want: all},
		{level: logging.InfoLevel, want: all[1:]},
		{level: logging.WarnLevel, want: all[2:]},
		{level: logging.ErrorLevel, want: all[3:]},
		{level: "", want: all[1:]},
	} {
		T.Run("at level "+string(tc.level), func(t *testing.T) {
			t.Parallel()

			emit := func(l logging.Logger) {
				l.Debug("debug")
				l.Info("info")
				l.Warn("warn")
				l.Error("error", errors.New("blah"))
			}

			exporter := &recordingExporter{}
			provider := log.NewLoggerProvider(log.WithProcessor(log.NewSimpleProcessor(exporter)))

			l := newLogger(io.Discard, tc.level, t.Name(), provider)
			emit(l)
			// A derived logger has a handler of its own, which has to keep the level.
			emit(l.WithName("derived").WithValue("key", "value"))
			must.NoError(t, l.Shutdown(t.Context()))

			test.Eq(t, slices.Concat(tc.want, tc.want), exporter.messages)
		})
	}

	T.Run("a group keeps the level too", func(t *testing.T) {
		t.Parallel()

		exporter := &recordingExporter{}
		provider := log.NewLoggerProvider(log.WithProcessor(log.NewSimpleProcessor(exporter)))

		grouped := newLogger(io.Discard, logging.ErrorLevel, t.Name(), provider).logger.WithGroup("group")
		grouped.Debug("debug")
		grouped.Error("error")

		test.Eq(t, []string{"error"}, exporter.messages)
	})
}

func TestNewOtelSlogLogger_levelWithACollector(t *testing.T) {
	t.Parallel()

	l, err := NewOtelSlogLogger(t.Context(), logging.ErrorLevel, t.Name(), &Config{CollectorEndpoint: "localhost:4317", Insecure: true})
	must.NoError(t, err)

	test.False(t, l.logger.Enabled(t.Context(), slogLevel(logging.DebugLevel)))
	test.True(t, l.logger.Enabled(t.Context(), slogLevel(logging.ErrorLevel)))
}
