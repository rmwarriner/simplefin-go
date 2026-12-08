package logx

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestLevelFor(t *testing.T) {
	want := []slog.Level{slog.LevelWarn, slog.LevelInfo, slog.LevelDebug, LevelTrace, LevelTrace}
	for v, l := range want {
		if got := LevelFor(v); got != l {
			t.Errorf("LevelFor(%d) = %v, want %v", v, got, l)
		}
	}
}

func TestHandler(t *testing.T) {
	var buf bytes.Buffer
	Setup(&buf, 1)
	slog.Info("hello", "n", 3, "s", "two words", "body", "a\nb")
	slog.Debug("hidden at -v")
	Trace("hidden too")
	got := buf.String()
	if got != "INFO  hello n=3 s=\"two words\" body=\"a\\nb\"\n" {
		t.Errorf("got %q", got)
	}

	buf.Reset()
	Setup(&buf, 3)
	Trace("deep", "k", "v")
	if !strings.Contains(buf.String(), "TRACE deep k=v") {
		t.Errorf("trace line: %q", buf.String())
	}
	if !Enabled(LevelTrace) {
		t.Error("trace should be enabled at -vvv")
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
}
