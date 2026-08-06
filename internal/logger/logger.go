// Package logger provides a structured JSON logger backed by Go's slog package.
// All log entries are written to stderr in JSON format with consistent field names.
// Use the With* helpers to attach domain-specific fields (task_id, shard_id, etc.).
package logger

import (
	"context"
	"log/slog"
	"os"
)

// Field keys used across the codebase for structured log correlation.
const (
	KeyTaskID   = "task_id"
	KeyShardID  = "shard_id"
	KeyTraceID  = "trace_id"
	KeyPlatform = "platform"
	KeyRepo     = "repo"
	KeyTool     = "tool"
	KeyModel    = "model"
	KeyError    = "error"
)

// contextKey is an unexported type for context keys in this package.
type contextKey struct{ name string }

var loggerCtxKey = &contextKey{"logger"}

// New creates a JSON slog.Logger writing to stderr.
// level is read from the LOG_LEVEL env var (default: "info").
func New() *slog.Logger {
	level := slog.LevelInfo
	if v := os.Getenv("LOG_LEVEL"); v != "" {
		var l slog.Level
		if err := l.UnmarshalText([]byte(v)); err == nil {
			level = l
		}
	}
	handler := slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level:level,
		AddSource: false,
	})
	return slog.New(handler)
}

// Default is the package-level logger used when no context logger is available.
var Default = New()

// WithContext stores logger l in ctx and returns the updated context.
func WithContext(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, loggerCtxKey, l)
}

// FromContext returns the logger stored in ctx, or Default if none.
func FromContext(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(loggerCtxKey).(*slog.Logger); ok && l != nil {
		return l
	}
	return Default
}

// WithTask returns a child logger annotated with task-level fields.
func WithTask(l *slog.Logger, taskID, platform, repo string) *slog.Logger {
	return l.With(
		slog.String(KeyTaskID, taskID),
		slog.String(KeyPlatform, platform),
		slog.String(KeyRepo, repo),
	)
}

// WithShard returns a child logger annotated with shard-level fields.
func WithShard(l *slog.Logger, shardID, filePath string) *slog.Logger {
	return l.With(
		slog.String(KeyShardID, shardID),
		slog.String("file_path", filePath),
	)
}

// WithTrace returns a child logger annotated with a trace_id.
func WithTrace(l *slog.Logger, traceID string) *slog.Logger {
	return l.With(slog.String(KeyTraceID, traceID))
}

// Err returns an slog.Attr for an error value.
func Err(err error) slog.Attr {
	if err == nil {
		return slog.String(KeyError, "")
	}
	return slog.String(KeyError, err.Error())
}
