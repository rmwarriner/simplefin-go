// Package logx configures leveled logging for -v/-vv/-vvv and adds the
// TRACE level that log/slog lacks. Logs go to stderr so they never mix with
// exported data on stdout.
//
// Never log credentials: access URLs go through simplefin.Redacted.
package logx

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// LevelTrace is below slog.LevelDebug.
const LevelTrace = slog.Level(-8)

// LevelFor maps a -v count to a level: 0 WARN, 1 INFO, 2 DEBUG, 3+ TRACE.
func LevelFor(verbosity int) slog.Level {
	switch {
	case verbosity <= 0:
		return slog.LevelWarn
	case verbosity == 1:
		return slog.LevelInfo
	case verbosity == 2:
		return slog.LevelDebug
	}
	return LevelTrace
}

// Setup installs the default logger.
func Setup(w io.Writer, verbosity int) {
	level := LevelFor(verbosity)
	slog.SetDefault(slog.New(&handler{w: w, level: level, mu: &sync.Mutex{}, times: level <= slog.LevelDebug}))
}

// Trace logs at TRACE level.
func Trace(msg string, args ...any) {
	slog.Default().Log(context.Background(), LevelTrace, msg, args...)
}

// Enabled reports whether a level is being logged (to skip costly work).
func Enabled(l slog.Level) bool {
	return slog.Default().Enabled(context.Background(), l)
}

// LevelName renders a level, including TRACE.
func LevelName(l slog.Level) string {
	if l <= LevelTrace {
		return "TRACE"
	}
	return l.String()
}

// handler prints "LEVEL message key=value ..." lines, with a timestamp at
// DEBUG and TRACE so timings can be read off the log.
type handler struct {
	w     io.Writer
	level slog.Level
	mu    *sync.Mutex
	attrs []slog.Attr
	group string
	times bool
}

func (h *handler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.level }

func (h *handler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	if h.times {
		b.WriteString(r.Time.Format("15:04:05.000"))
		b.WriteByte(' ')
	}
	fmt.Fprintf(&b, "%-5s %s", LevelName(r.Level), r.Message)
	write := func(a slog.Attr) {
		a.Value = a.Value.Resolve()
		if a.Equal(slog.Attr{}) {
			return
		}
		key := a.Key
		if h.group != "" {
			key = h.group + "." + key
		}
		b.WriteByte(' ')
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(formatValue(a.Value))
	}
	for _, a := range h.attrs {
		write(a)
	}
	r.Attrs(func(a slog.Attr) bool {
		write(a)
		return true
	})
	b.WriteByte('\n')
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.w, b.String())
	return err
}

func formatValue(v slog.Value) string {
	var s string
	switch v.Kind() {
	case slog.KindDuration:
		s = v.Duration().Round(time.Millisecond).String()
	case slog.KindTime:
		s = v.Time().Format("2006-01-02 15:04:05")
	default:
		s = v.String()
	}
	if s == "" || strings.ContainsAny(s, " \t\n\r\"=") {
		return fmt.Sprintf("%q", s)
	}
	return s
}

func (h *handler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	c.attrs = append(append([]slog.Attr(nil), h.attrs...), as...)
	return &c
}

func (h *handler) WithGroup(name string) slog.Handler {
	c := *h
	if c.group != "" {
		name = c.group + "." + name
	}
	c.group = name
	return &c
}
