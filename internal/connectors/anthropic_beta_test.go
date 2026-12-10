package connectors

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestCheckAndForwardMergesPublishedAndCallerBetas(t *testing.T) {
	t.Parallel()
	var profile Profile
	for _, candidate := range Profiles() {
		if candidate.ID == "anthropic-messages" {
			profile = candidate
			break
		}
	}
	if profile.ID == "" {
		t.Fatal("anthropic-messages built-in profile not found")
	}
	cfg := Config{
		Kind:            KindAnthropic,
		ProfileID:       profile.ID,
		ProfileRevision: profile.Revision,
		SemanticHeaders: map[string]string{"Anthropic-Beta": "prompt-caching-2024-07-31, shared-beta"},
	}
	caller := http.Header{"Anthropic-Beta": {"shared-beta", "token-counting-2024-11-01"}}
	if param, message := CheckTransformedCallerHeaders(wire.Anthropic, caller, []Config{cfg}); param != "" {
		t.Fatalf("unexpected header error for %s: %s", param, message)
	}
	updated := cfg.WithTransformedCallerHeaders(wire.Anthropic, wire.Anthropic, caller)
	got, ok := updated.SemanticHeader("Anthropic-Beta")
	if !ok || got != "prompt-caching-2024-07-31,shared-beta,token-counting-2024-11-01" {
		t.Fatalf("merged beta = %q (%v)", got, ok)
	}

	tooLong := http.Header{"Anthropic-Beta": {strings.Repeat("a", maxBetaBytes+1)}}
	if param, _ := CheckTransformedCallerHeaders(wire.Anthropic, tooLong, []Config{cfg}); param != "anthropic-beta" {
		t.Fatal("expected oversized Anthropic-Beta header to be rejected")
	}
}
