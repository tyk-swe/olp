package allowance

import (
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
)

// Fixture fields are pinned from the official client openai/codex c0100ad,
// codex-rs/codex-backend-openapi-models RateLimitStatusPayload,
// RateLimitStatusDetails, RateLimitWindowSnapshot and CreditStatusDetails,
// fetched 2026-11-05 from raw.githubusercontent.com.

var usageNow = time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)

const validUsage = `{
  "plan_type": "plus",
  "rate_limit": {
    "allowed": true,
    "limit_reached": false,
    "primary_window": {"used_percent": 25, "limit_window_seconds": 18000, "reset_after_seconds": 3600, "reset_at": 1794038400},
    "secondary_window": {"used_percent": 40, "limit_window_seconds": 604800, "reset_after_seconds": 7200, "reset_at": 1794643200}
  },
  "credits": {"has_credits": true, "unlimited": false, "balance": "12.50"},
  "additional_rate_limits": null
}`

func window(t *testing.T, a code.Allowance, limit, name string) code.AllowanceWindow {
	t.Helper()
	for _, w := range a.Windows {
		if w.LimitID == limit && w.Window == name {
			return w
		}
	}
	t.Fatalf("missing window %s/%s in %+v", limit, name, a.Windows)
	return code.AllowanceWindow{}
}

func TestParseUsageRejectsMalformed(t *testing.T) {
	cases := map[string]string{
		"not json":              `{`,
		"trailing data":         validUsage + `{}`,
		"missing plan_type":     `{"rate_limit": null, "credits": null}`,
		"plan_type not string":  `{"plan_type": 3, "rate_limit": null}`,
		"plan_type empty":       `{"plan_type": "", "rate_limit": null}`,
		"rate_limit not object": `{"plan_type": "plus", "rate_limit": "yes"}`,
		"allowed not bool":      `{"plan_type": "plus", "rate_limit": {"allowed": "true", "limit_reached": false, "primary_window": null, "secondary_window": null}}`,
		"limit_reached missing": `{"plan_type": "plus", "rate_limit": {"allowed": true, "primary_window": null, "secondary_window": null}}`,
		"used_percent string":   `{"plan_type": "plus", "rate_limit": {"allowed": true, "limit_reached": false, "primary_window": {"used_percent": "25", "limit_window_seconds": 18000, "reset_after_seconds": 1, "reset_at": 1794038400}, "secondary_window": null}}`,
		"used_percent float":    `{"plan_type": "plus", "rate_limit": {"allowed": true, "limit_reached": false, "primary_window": {"used_percent": 25.5, "limit_window_seconds": 18000, "reset_after_seconds": 1, "reset_at": 1794038400}, "secondary_window": null}}`,
		"used_percent missing":  `{"plan_type": "plus", "rate_limit": {"allowed": true, "limit_reached": false, "primary_window": {"limit_window_seconds": 18000, "reset_after_seconds": 1, "reset_at": 1794038400}, "secondary_window": null}}`,
		"used_percent negative": `{"plan_type": "plus", "rate_limit": {"allowed": true, "limit_reached": false, "primary_window": {"used_percent": -1, "limit_window_seconds": 18000, "reset_after_seconds": 1, "reset_at": 1794038400}, "secondary_window": null}}`,
		"reset_at zero":         `{"plan_type": "plus", "rate_limit": {"allowed": true, "limit_reached": false, "primary_window": {"used_percent": 1, "limit_window_seconds": 18000, "reset_after_seconds": 1, "reset_at": 0}, "secondary_window": null}}`,
		"reset_at string":       `{"plan_type": "plus", "rate_limit": {"allowed": true, "limit_reached": false, "primary_window": {"used_percent": 1, "limit_window_seconds": 18000, "reset_after_seconds": 1, "reset_at": "1794038400"}, "secondary_window": null}}`,
		"seconds string":        `{"plan_type": "plus", "rate_limit": {"allowed": true, "limit_reached": false, "primary_window": {"used_percent": 1, "limit_window_seconds": "18000", "reset_after_seconds": 1, "reset_at": 1794038400}, "secondary_window": null}}`,
		"credits balance num":   `{"plan_type": "plus", "rate_limit": null, "credits": {"has_credits": true, "unlimited": false, "balance": 12.5}}`,
		"credits has string":    `{"plan_type": "plus", "rate_limit": null, "credits": {"has_credits": "true", "unlimited": false, "balance": null}}`,
		"credits bad balance":   `{"plan_type": "plus", "rate_limit": null, "credits": {"has_credits": true, "unlimited": false, "balance": "lots"}}`,
		"additional not array":  `{"plan_type": "plus", "rate_limit": null, "additional_rate_limits": {}}`,
		"everything null":       `{"plan_type": "plus", "rate_limit": null, "credits": null, "additional_rate_limits": null}`,
		"windows null only":     `{"plan_type": "plus", "rate_limit": {"allowed": true, "limit_reached": false, "primary_window": null, "secondary_window": null}, "credits": null}`,
	}
	for name, body := range cases {
		if allowance, ok := ParseUsage([]byte(body), usageNow); ok {
			t.Errorf("%s must write nothing, got %+v", name, allowance)
		}
	}
}
