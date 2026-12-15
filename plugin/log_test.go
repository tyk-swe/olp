package plugin

import (
	"log/slog"
	"maps"
	"testing"
	"time"
)

func TestHostLogRecords(t *testing.T) {
	t.Parallel()
	parent := hostHandler{}.WithAttrs([]slog.Attr{slog.String("id", "base")}).(hostHandler)
	child := parent.WithGroup("request").WithGroup("").WithAttrs([]slog.Attr{slog.Int("attempt", 2)}).(hostHandler)
	for level, want := range map[slog.Level]string{slog.LevelDebug: "debug", slog.LevelInfo: "info", slog.LevelWarn: "warn", slog.LevelError: "error"} {
		r := slog.NewRecord(time.Time{}, level, "event", 0)
		r.AddAttrs(slog.Group("details", "valid", true), slog.Group("", "path", "/"), slog.String("", "ignored"))
		got := child.record(r)
		if got.Level != want || got.Message != "event" ||
			!maps.Equal(got.Attrs, map[string]string{"id": "base", "request.attempt": "2", "request.details.valid": "true", "request.path": "/"}) {
			t.Error(got)
		}
	}
	if got := parent.record(slog.Record{}); !maps.Equal(got.Attrs, map[string]string{"id": "base"}) {
		t.Fatal(got)
	}
}
