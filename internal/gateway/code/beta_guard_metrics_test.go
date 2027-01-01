package code

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	codemode "github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/cloak"
)

func gatherCollector(t *testing.T, collector prometheus.Collector) map[string]*dto.MetricFamily {
	t.Helper()
	reg := prometheus.NewRegistry()
	if err := reg.Register(collector); err != nil {
		t.Fatalf("register collector: %v", err)
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	out := make(map[string]*dto.MetricFamily, len(families))
	for _, f := range families {
		out[f.GetName()] = f
	}
	return out
}

func metricValue(f *dto.MetricFamily, labels map[string]string) (float64, bool) {
	if f == nil {
		return 0, false
	}
	for _, m := range f.GetMetric() {
		matched := len(m.GetLabel()) == len(labels)
		for _, pair := range m.GetLabel() {
			if labels[pair.GetName()] != pair.GetValue() {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		if m.Counter != nil {
			return m.Counter.GetValue(), true
		}
		if m.Gauge != nil {
			return m.Gauge.GetValue(), true
		}
	}
	return 0, false
}

func TestInspectUpstreamStatusLogsAndCountsOnlyNewlyRefusedBetas(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	f := New(Dependencies{
		Log: logger,
		Now: func() time.Time { return now },
	})
	attempt := &codeAttempt{
		attemptSpec: attemptSpec{
			adapter:      codemode.AdapterClaude,
			cloakProfile: cloak.ProfileClaudeCodeCLI,
			endpoint:     codeadapter.Endpoint{Protocol: codemode.ProtocolMessages},
			upstreamHost: "api.anthropic.com",
		},
	}

	errPayload := `{"error":{"type":"invalid_request_error","message":"unsupported beta header(s): redact-thinking-2026-02-12, unknown-caller-beta-2026-05-01"}}`
	makeResp := func() *http.Response {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(errPayload)),
		}
	}

	// First refusal: logs 2 warning entries and increments both managed and "other" counters once.
	resp1 := makeResp()
	defer func() { _ = resp1.Body.Close() }()
	f.inspectUpstreamStatus(context.Background(), attempt, resp1, 0)

	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 warning log lines for 2 newly refused betas, got %d:\n%s", len(lines), logBuf.String())
	}
	if !strings.Contains(logBuf.String(), `"beta":"redact-thinking-2026-02-12"`) ||
		!strings.Contains(logBuf.String(), `"beta":"unknown-caller-beta-2026-05-01"`) {
		t.Fatalf("expected both refused beta names in warning logs, got:\n%s", logBuf.String())
	}

	families := gatherCollector(t, f.Metrics())
	if v, ok := metricValue(families["olp_code_beta_refusals_total"], map[string]string{
		"profile": string(cloak.ProfileClaudeCodeCLI),
		"beta":    "redact-thinking-2026-02-12",
	}); !ok || v != 1 {
		t.Fatalf("managed beta refusal counter = (%v, %v), want (1, true)", v, ok)
	}
	if v, ok := metricValue(families["olp_code_beta_refusals_total"], map[string]string{
		"profile": string(cloak.ProfileClaudeCodeCLI),
		"beta":    "other",
	}); !ok || v != 1 {
		t.Fatalf("unknown beta refusal counter bucketed under 'other' = (%v, %v), want (1, true)", v, ok)
	}
	if v, ok := metricValue(families["olp_code_beta_suppressed_active"], nil); !ok || v != 2 {
		t.Fatalf("active suppressed gauge = (%v, %v), want (2, true)", v, ok)
	}

	// Second identical refusal within TTL: must NOT emit new logs or increment counters.
	logBuf.Reset()
	resp2 := makeResp()
	defer func() { _ = resp2.Body.Close() }()
	f.inspectUpstreamStatus(context.Background(), attempt, resp2, 0)
	if logBuf.Len() != 0 {
		t.Fatalf("expected no duplicate warning logs for already-suppressed betas, got:\n%s", logBuf.String())
	}
	families = gatherCollector(t, f.Metrics())
	if v, _ := metricValue(families["olp_code_beta_refusals_total"], map[string]string{
		"profile": string(cloak.ProfileClaudeCodeCLI),
		"beta":    "redact-thinking-2026-02-12",
	}); v != 1 {
		t.Fatalf("managed beta refusal counter incremented on duplicate refusal: got %v, want 1", v)
	}

	// After TTL expires, active suppressed gauge drops to 0 and a subsequent refusal counts again.
	now = now.Add(31 * time.Minute)
	families = gatherCollector(t, f.Metrics())
	if v, ok := metricValue(families["olp_code_beta_suppressed_active"], nil); !ok || v != 0 {
		t.Fatalf("active suppressed gauge after TTL = (%v, %v), want (0, true)", v, ok)
	}
}
