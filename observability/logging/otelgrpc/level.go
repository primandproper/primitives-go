package otelgrpc

import (
	"context"
	"log/slog"

	"github.com/primandproper/primitives-go/v3/observability/logging"
)

// slogLevel returns lvl as log/slog names it. A level that is not one of the logging
// package's reads as InfoLevel, as it does for every backend.
func slogLevel(lvl logging.Level) slog.Level {
	switch lvl {
	case logging.DebugLevel:
		return slog.LevelDebug
	case logging.WarnLevel:
		return slog.LevelWarn
	case logging.ErrorLevel:
		return slog.LevelError
	case logging.InfoLevel:
		return slog.LevelInfo
	default:
		return slog.LevelInfo
	}
}

var _ slog.Handler = (*levelHandler)(nil)

// levelHandler keeps records below level from next.
type levelHandler struct {
	next  slog.Handler
	level slog.Level
}

// Enabled implements slog.Handler.
func (h *levelHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.level && h.next.Enabled(ctx, level)
}

// Handle implements slog.Handler. The fan-out asks Enabled before it calls this.
//
//nolint:gocritic // slog.Handler passes the record by value
func (h *levelHandler) Handle(ctx context.Context, record slog.Record) error {
	return h.next.Handle(ctx, record)
}

// WithAttrs implements slog.Handler.
func (h *levelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &levelHandler{next: h.next.WithAttrs(attrs), level: h.level}
}

// WithGroup implements slog.Handler.
func (h *levelHandler) WithGroup(name string) slog.Handler {
	return &levelHandler{next: h.next.WithGroup(name), level: h.level}
}
