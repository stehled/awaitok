// Package activity emits service events separately from the durable audit trail.
// Use only constant names, operational states, counts and server-assigned IDs.
// Never pass errors, request data, account identifiers or destinations.
package activity

import (
	"context"
	"errors"
	"log/slog"
	"os"
)

func stream(file *os.File) *slog.Logger {
	level := slog.LevelInfo
	if os.Getenv("AWAITOK_LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewJSONHandler(file, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			switch a.Key {
			case slog.TimeKey:
				return slog.Time(slog.TimeKey, a.Value.Time().UTC())
			case slog.MessageKey:
				a.Key = "event"
			}
			return a
		},
	}))
}

var output, diagnostics = stream(os.Stdout), stream(os.Stderr)

func Log(level slog.Level, component, event string, fields ...slog.Attr) {
	logger := output
	if level >= slog.LevelWarn {
		logger = diagnostics
	}
	logger.LogAttrs(context.Background(), level, event, append([]slog.Attr{slog.String("component", component)}, fields...)...)
}

var ErrPanic = errors.New("worker panic")

// Run isolates a background task at its goroutine boundary. A panic must
// trigger normal service shutdown without printing its value or stack.
func Run(task func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = ErrPanic
		}
	}()
	return task()
}
