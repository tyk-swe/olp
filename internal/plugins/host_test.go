package plugins

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/plugin/abi"
)

func TestHostPinningAndEviction(t *testing.T) {
	t.Parallel()
	host := NewHost(&Runtime{log: slog.New(slog.DiscardHandler)}, nil)

	pinned := &hosted{loaded: make(chan struct{}), module: &Module{}, pins: 1, used: 1}
	close(pinned.loaded)
	host.hosted["pinned"] = pinned

	for i := range maxHosted + 2 {
		entry := &hosted{loaded: make(chan struct{}), module: &Module{}, used: uint64(i + 2)}
		close(entry.loaded)
		host.hosted[string(rune('a'+i))] = entry
	}

	evicted := host.evictExcess()
	if len(evicted) != 2 {
		t.Fatalf("evicted %d modules, want 2", len(evicted))
	}
	if _, ok := host.hosted["pinned"]; !ok {
		t.Fatal("pinned module was evicted")
	}
	if len(host.hosted) != maxHosted+1 {
		t.Fatalf("hosted count = %d, want %d (1 pinned + %d unpinned)", len(host.hosted), maxHosted+1, maxHosted)
	}

	pinned.pins = 0
	evicted = host.evictExcess()
	if len(evicted) != 1 {
		t.Fatalf("evicted %d modules after unpin, want 1", len(evicted))
	}
	if _, ok := host.hosted["pinned"]; ok {
		t.Fatal("oldest unpinned module was not evicted after unpin")
	}
}

func TestHostCapabilityCheckAndManifestCache(t *testing.T) {
	t.Parallel()
	host := NewHost(&Runtime{log: slog.New(slog.DiscardHandler)}, nil)
	manifest := abi.Manifest{
		Name:    "provider-only",
		Version: "1.0.0",
		Origins: []string{"https://api.example.test"},
	}
	entry := &hosted{
		loaded:   make(chan struct{}),
		module:   &Module{},
		manifest: manifest,
		verified: time.Now(),
	}
	close(entry.loaded)
	host.hosted["digest-1"] = entry

	got, err := host.Manifest(context.Background(), "digest-1")
	if err != nil {
		t.Fatalf("Manifest() error = %v", err)
	}
	if got.Name != manifest.Name {
		t.Fatalf("Manifest().Name = %q, want %q", got.Name, manifest.Name)
	}

	if _, err := host.RoutePredicate(context.Background(), "digest-1", abi.RoutePredicate{Route: "r"}); err == nil {
		t.Fatal("RoutePredicate() succeeded without route_predicate capability")
	}
	if _, err := host.Guardrail(context.Background(), "digest-1", abi.GuardrailRequest{Guardrail: "g"}); err == nil {
		t.Fatal("Guardrail() succeeded without guardrail capability")
	}
}

func TestOutputRedactsSecrets(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	out := newOutput(logger, []string{"super-secret-token"})
	out.record(abi.LogRecord{
		Level:   "info",
		Message: "token is super-secret-token",
		Attrs:   map[string]string{"auth": "Bearer super-secret-token"},
	})
	logged := buf.String()
	if strings.Contains(logged, "super-secret-token") {
		t.Fatalf("secret leaked in log output: %s", logged)
	}
	if !strings.Contains(logged, "[REDACTED]") {
		t.Fatalf("expected redaction placeholder in log output: %s", logged)
	}
}
