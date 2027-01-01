package exports

import (
	"bytes"
	"encoding/hex"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

func sptr(s string) *string { return &s }

func TestFilterSnapshotRoundTrip(t *testing.T) {
	statusCode := 502
	hasFeedback := true
	feedbackMin := 0.5
	hasPayload := true
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	traceBytes, _ := hex.DecodeString("0123456789abcdef0123456789abcdef")

	orig := reports.RequestFilters{
		Route:            sptr("/v1/chat/completions"),
		ProviderID:       sptr("openai"),
		Model:            sptr("gpt-4o"),
		APIKey:           sptr("key-1"),
		Operation:        sptr("chat.completions"),
		StatusCode:       &statusCode,
		StatusClass:      sptr("5xx"),
		CacheResult:      sptr("miss"),
		TraceID:          traceBytes,
		RequestID:        sptr("req-123"),
		ErrorClass:       sptr("upstream_5xx"),
		AttributionKey:   sptr("env"),
		AttributionValue: sptr("prod"),
		Attributions:     []reports.AttributionFilter{{Key: "team", Value: sptr("core")}},
		AttributionMatch: "all",
		SessionID:        sptr("sess-1"),
		StartedAfter:     &start,
		StartedBefore:    &end,
		HasFeedback:      &hasFeedback,
		FeedbackMin:      &feedbackMin,
		Search:           sptr("hello"),
		HasPayload:       &hasPayload,
		GuardrailID:      sptr("pii"),
		GuardrailOutcome: sptr("blocked"),
		ProjectID:        sptr("proj-1"),
	}

	snap := SnapshotFromFilters(orig)
	scope := reports.OnlyProjects("proj-1", "proj-2")
	restored, err := snap.ToRequestFilters(scope)
	if err != nil {
		t.Fatalf("ToRequestFilters: %v", err)
	}

	if restored.Route == nil || *restored.Route != *orig.Route {
		t.Fatalf("route mismatch: %v", restored.Route)
	}
	if restored.ProviderID == nil || *restored.ProviderID != *orig.ProviderID {
		t.Fatalf("provider_id mismatch: %v", restored.ProviderID)
	}
	if restored.StatusCode == nil || *restored.StatusCode != statusCode {
		t.Fatalf("status_code mismatch: %v", restored.StatusCode)
	}
	if restored.StartedAfter == nil || !restored.StartedAfter.Equal(start) {
		t.Fatalf("started_after mismatch: %v", restored.StartedAfter)
	}
	if restored.StartedBefore == nil || !restored.StartedBefore.Equal(end) {
		t.Fatalf("started_before mismatch: %v", restored.StartedBefore)
	}
	if !bytes.Equal(restored.TraceID, traceBytes) {
		t.Fatalf("trace_id mismatch: %x", restored.TraceID)
	}
	if len(restored.Attributions) != 1 || restored.Attributions[0].Key != "team" || restored.Attributions[0].Value == nil || *restored.Attributions[0].Value != "core" {
		t.Fatalf("attributions mismatch: %+v", restored.Attributions)
	}
}

func TestPrincipalKey(t *testing.T) {
	userPrincipal := authz.Principal{User: authz.User{ID: "user-123"}, Kind: "user"}
	if got := PrincipalKey(userPrincipal); got != "user:user-123" {
		t.Fatalf("user principal key = %q, want user:user-123", got)
	}

	tokenPrincipal := authz.Principal{Kind: "machine", Token: "tok-456"}
	if got := PrincipalKey(tokenPrincipal); got != "token:tok-456" {
		t.Fatalf("token principal key = %q, want token:tok-456", got)
	}
}
