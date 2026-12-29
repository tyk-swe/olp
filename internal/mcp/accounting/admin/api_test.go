package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
)

func TestResolveAmount(t *testing.T) {
	str := func(v string) *string { return &v }
	for _, raw := range []*string{nil, str("")} {
		got, err := resolveAmount(raw, "observed_cost")
		if err != nil || got != "0" {
			t.Errorf("resolveAmount(%v) = %q, %v; want 0, nil", raw, got, err)
		}
	}
	got, err := resolveAmount(str("12.340"), "observed_cost")
	if err != nil || got != "12.340" {
		t.Errorf("resolveAmount(decimal) = %q, %v", got, err)
	}
	for _, raw := range []string{"-1", "1e3", "1.", ".5", "1,000", " 1"} {
		if _, err := resolveAmount(str(raw), "observed_cost"); err == nil {
			t.Errorf("resolveAmount accepted %q", raw)
		}
	}
}

func TestValidateResolveInput(t *testing.T) {
	digest := sha256.Sum256([]byte("evidence"))
	valid := hex.EncodeToString(digest[:])
	if err := validateResolveInput(ResolveSettled, valid); err != nil {
		t.Fatalf("validateResolveInput(settled, valid digest): %v", err)
	}
	if err := validateResolveInput(ResolveNotAccepted, valid); err != nil {
		t.Fatalf("validateResolveInput(not_accepted, valid digest): %v", err)
	}
	if err := validateResolveInput(ResolveOutcome("refunded"), valid); err == nil {
		t.Error("validateResolveInput accepted an unknown outcome")
	}
	for _, bad := range []string{"", strings.ToUpper(valid), valid[:32], valid + "00"} {
		if err := validateResolveInput(ResolveSettled, bad); err == nil {
			t.Errorf("validateResolveInput accepted digest %q", bad)
		}
	}
}

func TestCheckResolveBoundsAgainstHeldDebit(t *testing.T) {
	call := ToolCall{CostBound: "10", ChargeBound: "10", ObservedCost: "4", ObservedCharge: "9"}
	if err := checkResolveBounds(call, "6", "1"); err != nil {
		t.Fatalf("checkResolveBounds rejected amounts that reach the bound exactly: %v", err)
	}
	if err := checkResolveBounds(call, "6.01", "0"); err == nil {
		t.Error("checkResolveBounds accepted cost past the held bound")
	}
	if err := checkResolveBounds(call, "0", "1.01"); err == nil {
		t.Error("checkResolveBounds accepted charge past the held bound")
	}
}

func TestResolveOutcomeStatus(t *testing.T) {
	if got := ResolveSettled.status(); got != accounting.StatusSettled {
		t.Errorf("ResolveSettled status = %q, want %q", got, accounting.StatusSettled)
	}
	if got := ResolveNotAccepted.status(); got != accounting.StatusNotAccepted {
		t.Errorf("ResolveNotAccepted status = %q, want %q", got, accounting.StatusNotAccepted)
	}
}

func TestParseCommonToolCallQuery(t *testing.T) {
	validID := uuid.NewString()
	valid := url.Values{
		"api_key_id": {validID},
		"toolset_id": {validID},
		"server_id":  {validID},
		"tool_alias": {"t_" + strings.Repeat("a", 32) + "_" + strings.Repeat("b", 32)},
		"status":     {"upstream_error"},
		"is_error":   {"true"},
	}
	got, err := parseCommonToolCallQuery(valid)
	if err != nil {
		t.Fatalf("parseCommonToolCallQuery(valid): %v", err)
	}
	if got.server != validID || got.status != "upstream_error" || got.isError == nil || !*got.isError {
		t.Fatalf("unexpected parsed query: %+v", got)
	}

	cases := []struct {
		name  string
		query url.Values
	}{
		{"invalid api_key_id", url.Values{"api_key_id": {"not-a-uuid"}}},
		{"invalid toolset_id", url.Values{"toolset_id": {"not-a-uuid"}}},
		{"invalid server_id", url.Values{"server_id": {"not-a-uuid"}}},
		{"too long tool_alias", url.Values{"tool_alias": {strings.Repeat("x", 129)}}},
		{"invalid status", url.Values{"status": {"bogus"}}},
		{"invalid is_error", url.Values{"is_error": {"yes"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseCommonToolCallQuery(tc.query); err == nil {
				t.Errorf("parseCommonToolCallQuery(%v) succeeded, want error", tc.query)
			}
		})
	}
}

func TestParseTimeAndAnalyticsWindow(t *testing.T) {
	t0 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	if err := validateAnalyticsWindow(t0, t0.Add(24*time.Hour)); err != nil {
		t.Fatalf("24h window rejected: %v", err)
	}
	if err := validateAnalyticsWindow(t0, t0.Add(30*24*time.Hour)); err != nil {
		t.Fatalf("30d window rejected: %v", err)
	}
	if err := validateAnalyticsWindow(t0, t0); err == nil {
		t.Error("zero-width window accepted")
	}
	if err := validateAnalyticsWindow(t0.Add(time.Second), t0); err == nil {
		t.Error("inverted window accepted")
	}
	if err := validateAnalyticsWindow(t0, t0.Add(30*24*time.Hour+time.Second)); err == nil {
		t.Error("window over 30d accepted")
	}
	if _, err := parseRequiredTime(url.Values{}, "start"); err == nil {
		t.Error("missing required start accepted")
	}
	if _, err := parseOptionalTime(url.Values{"started_after": {"2026-03-01"}}, "started_after"); err == nil {
		t.Error("non-RFC3339 timestamp accepted")
	}
}

func TestParseAnalyticsParams(t *testing.T) {
	if g, err := parseAnalyticsGranularity(""); err != nil || g != GranularityHour {
		t.Fatalf("default granularity = %q, %v; want hour, nil", g, err)
	}
	if g, err := parseAnalyticsGranularity("DAY"); err != nil || g != GranularityDay {
		t.Fatalf("day granularity = %q, %v; want day, nil", g, err)
	}
	if _, err := parseAnalyticsGranularity("week"); err == nil {
		t.Error("week granularity accepted")
	}
	for _, dim := range []string{"", "server", "tool_alias", "status", "project", "api_key"} {
		if _, err := parseAnalyticsDimension(dim); err != nil {
			t.Errorf("valid dimension %q rejected: %v", dim, err)
		}
	}
	if _, err := parseAnalyticsDimension("unknown"); err == nil {
		t.Error("unknown dimension accepted")
	}
	if l, err := parseAnalyticsLimit(""); err != nil || l != defaultAnalyticsBreakLimit {
		t.Fatalf("default limit = %d, %v", l, err)
	}
	for _, bad := range []string{"0", "-1", "201", "abc"} {
		if _, err := parseAnalyticsLimit(bad); err == nil {
			t.Errorf("invalid limit %q accepted", bad)
		}
	}
}

func TestComputeDurationMS(t *testing.T) {
	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	if got := computeDurationMS(start, nil); got != nil {
		t.Fatalf("pending duration = %v, want nil", *got)
	}
	end := start.Add(245*time.Millisecond + 600*time.Microsecond)
	got := computeDurationMS(start, &end)
	if got == nil || *got != 246 {
		t.Fatalf("completed duration = %v, want 246", got)
	}
}

func TestToolCallMetricsFinalize(t *testing.T) {
	empty := ToolCallMetrics{}
	empty.finalize()
	if empty.ErrorRate != 0 {
		t.Fatalf("empty error rate = %v, want 0", empty.ErrorRate)
	}
	populated := ToolCallMetrics{CallCount: 4, ErrorCount: 1}
	populated.finalize()
	if populated.ErrorRate != 0.25 {
		t.Fatalf("error rate = %v, want 0.25", populated.ErrorRate)
	}
}
