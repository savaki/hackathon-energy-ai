// Package logging adapts log/slog to core.Logger.
//
// core.Logger exists so that no package outside this one depends on a concrete
// logging library. The adapter is deliberately thin: argument semantics are
// slog's (alternating key/value pairs, or pre-built slog.Attr values), so
// anything the standard library accepts works unchanged.
package logging

import (
	"context"
	"io"
	"log/slog"
	"runtime"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// Logger adapts a *slog.Logger to core.Logger. The zero value is not usable;
// construct one with New, Text, JSON or Discard. It is safe for concurrent use
// because *slog.Logger is.
type Logger struct {
	l *slog.Logger
}

// New wraps an existing *slog.Logger. Passing nil yields a logger that discards
// everything, so a missing dependency degrades to silence rather than a nil
// pointer panic in a Lambda at 3am.
func New(l *slog.Logger) Logger {
	if l == nil {
		return Logger{l: slog.New(slog.DiscardHandler)}
	}
	return Logger{l: l}
}

// Text returns a Logger writing human-readable key=value lines to w at or above
// level. This is the local CLI default.
func Text(w io.Writer, level slog.Level) Logger {
	return New(slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level})))
}

// JSON returns a Logger writing one JSON object per line to w at or above
// level. This is the Lambda default: CloudWatch Logs Insights can query the
// fields directly.
func JSON(w io.Writer, level slog.Level) Logger {
	return New(slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})))
}

// Discard returns a Logger that drops every record. Intended for tests that do
// not assert on log output.
func Discard() Logger { return New(nil) }

// Slog returns the underlying *slog.Logger, for the rare caller that needs
// slog-specific features (contexts, groups) the core.Logger seam omits.
func (a Logger) Slog() *slog.Logger { return a.l }

// Debug logs at debug level. args are slog-style alternating keys and values.
func (a Logger) Debug(msg string, args ...any) { a.log(slog.LevelDebug, msg, args...) }

// Info logs at info level. args are slog-style alternating keys and values.
func (a Logger) Info(msg string, args ...any) { a.log(slog.LevelInfo, msg, args...) }

// Warn logs at warn level. args are slog-style alternating keys and values.
func (a Logger) Warn(msg string, args ...any) { a.log(slog.LevelWarn, msg, args...) }

// Error logs at error level. args are slog-style alternating keys and values.
func (a Logger) Error(msg string, args ...any) { a.log(slog.LevelError, msg, args...) }

// With returns a Logger that includes args in every subsequent record, e.g.
//
//	log = log.With("source", job.Source, "job_id", job.ID)
func (a Logger) With(args ...any) core.Logger {
	if len(args) == 0 {
		return a
	}
	return Logger{l: a.l.With(args...)}
}

// log builds the record by hand rather than calling a.l.Info(...) so that the
// caller's source position is recorded instead of this adapter's. Without this
// every line in a handler with AddSource enabled would point at logging.go.
func (a Logger) log(level slog.Level, msg string, args ...any) {
	ctx := context.Background()
	if !a.l.Enabled(ctx, level) {
		return
	}
	// Skip: runtime.Callers, this method, the exported wrapper.
	var pcs [1]uintptr
	runtime.Callers(3, pcs[:])
	r := slog.NewRecord(time.Now(), level, msg, pcs[0])
	r.Add(args...)
	_ = a.l.Handler().Handle(ctx, r)
}

// Compile-time proof that the adapter satisfies the contract.
var _ core.Logger = Logger{}
