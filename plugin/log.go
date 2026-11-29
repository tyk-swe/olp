package plugin

import (
	"context"
	"log/slog"
	"maps"

	"github.com/tyk-swe/olp/plugin/abi"
)

var Log = slog.New(hostHandler{})

type hostHandler struct {
	attrs  map[string]string
	prefix string
}

func (hostHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h hostHandler) Handle(ctx context.Context, r slog.Record) error {
	_, err := callHost(ctx, abi.CapabilityLog, h.record(r))
	return err
}

func (h hostHandler) record(r slog.Record) abi.LogRecord {
	record := abi.LogRecord{Level: levelName(r.Level), Message: r.Message, Attrs: maps.Clone(h.attrs)}
	if record.Attrs == nil {
		record.Attrs = map[string]string{}
	}
	r.Attrs(func(a slog.Attr) bool {
		flatten(record.Attrs, h.prefix, a)
		return true
	})
	return record
}

func (h hostHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := hostHandler{attrs: maps.Clone(h.attrs), prefix: h.prefix}
	if next.attrs == nil {
		next.attrs = map[string]string{}
	}
	for _, a := range attrs {
		flatten(next.attrs, h.prefix, a)
	}
	return next
}

func (h hostHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return hostHandler{attrs: h.attrs, prefix: h.prefix + name + "."}
}

func flatten(into map[string]string, prefix string, a slog.Attr) {
	value := a.Value.Resolve()
	if value.Kind() != slog.KindGroup {
		if a.Key != "" {
			into[prefix+a.Key] = value.String()
		}
		return
	}
	if a.Key != "" {
		prefix += a.Key + "."
	}
	for _, member := range value.Group() {
		flatten(into, prefix, member)
	}
}

func levelName(level slog.Level) string {
	switch {
	case level < slog.LevelInfo:
		return "debug"
	case level < slog.LevelWarn:
		return "info"
	case level < slog.LevelError:
		return "warn"
	}
	return "error"
}
