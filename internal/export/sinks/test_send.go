package sinks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const (
	testRateLimit            = 5
	testRateWindow           = time.Minute
	maxTestResponseDrainSize = 65536
)

type testResult struct {
	Status     string  `json:"status"`
	DurationMs int64   `json:"duration_ms"`
	ErrorCode  *string `json:"error_code,omitempty"`
}

type testLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	now     func() time.Time
	entries map[string][]time.Time
}

func newTestLimiter(limit int, window time.Duration) *testLimiter {
	return &testLimiter{
		limit:   limit,
		window:  window,
		now:     time.Now,
		entries: make(map[string][]time.Time),
	}
}

func (l *testLimiter) allow(sinkID string) bool {
	if l == nil || l.limit <= 0 {
		return true
	}
	now := l.now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.entries) > MaxSinks {
		for id, stamps := range l.entries {
			kept := pruneStamps(stamps, cutoff)
			if len(kept) == 0 {
				delete(l.entries, id)
			} else {
				l.entries[id] = kept
			}
		}
	}

	stamps := pruneStamps(l.entries[sinkID], cutoff)
	if len(stamps) >= l.limit {
		l.entries[sinkID] = stamps
		return false
	}
	l.entries[sinkID] = append(stamps, now)
	return true
}

func pruneStamps(stamps []time.Time, cutoff time.Time) []time.Time {
	kept := stamps[:0]
	for _, ts := range stamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	return kept
}

func (a *API) test(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "sink_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	current, credentialID, err := loadForTest(ctx, a.server.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := a.writable(r, a.server.Pool, p, current.ProjectID); err != nil {
		return httpkit.Reply{}, err
	}
	if current.RetiredAt != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusConflict, "sink_retired", "Retired sinks cannot be tested.")
	}
	if !a.limiter.allow(current.ID) {
		return httpkit.Reply{}, problem.Fail(http.StatusTooManyRequests, "sink_test_rate_limit", "Wait a minute before sending another test to this sink.")
	}
	var secret []byte
	if credentialID != nil {
		if a.secrets.Keys == nil {
			code := "credential"
			return httpkit.OK(testResult{Status: "failed", DurationMs: 0, ErrorCode: &code}), nil
		}
		secret, err = a.secrets.Keys.Read(ctx, a.server.Pool, a.secrets.Installation, *credentialID, secrets.SinkCredential)
		if err != nil {
			code := "credential"
			return httpkit.OK(testResult{Status: "failed", DurationMs: 0, ErrorCode: &code}), nil
		}
		defer clear(secret)
	}
	result := deliverTest(ctx, a.egress, *current, secret, time.Now().UTC())
	return httpkit.OK(result), nil
}

func deliverTest(ctx context.Context, policy *egress.Policy, sink Definition, secret []byte, now time.Time) testResult {
	start := time.Now()
	if policy == nil {
		return failedTest(time.Since(start), "endpoint")
	}
	target, err := policy.ValidateEndpoint(sink.Destination)
	if err != nil {
		return failedTest(time.Since(start), "endpoint")
	}
	testID := ids.New()
	streamName := "test"
	if len(sink.Streams) > 0 {
		streamName = sink.Streams[0]
	}
	body, err := json.Marshal(struct {
		Version int             `json:"version"`
		ID      string          `json:"id"`
		Stream  string          `json:"stream"`
		At      time.Time       `json:"occurred_at"`
		Test    bool            `json:"test"`
		Data    json.RawMessage `json:"data"`
	}{
		Version: 1,
		ID:      testID,
		Stream:  streamName,
		At:      now.UTC(),
		Test:    true,
		Data:    json.RawMessage(`{"test":true,"event":"olp.sink.test","message":"Synthetic test event from OpenLLMProxy"}`),
	})
	if err != nil {
		return failedTest(time.Since(start), "endpoint")
	}
	bounded, cancel := context.WithTimeout(ctx, destination.DeliveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(bounded, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return failedTest(time.Since(start), "network")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", testID)
	req.Header.Set("X-OLP-Event-ID", testID)
	if len(secret) > 0 {
		egress.SignBody(req.Header, secret, body)
	}
	client := policy.Client(destination.DeliveryTimeout)
	client.Timeout = destination.DeliveryTimeout
	response, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return failedTest(time.Since(start), "timeout")
		}
		return failedTest(time.Since(start), "network")
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxTestResponseDrainSize))
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return failedTest(time.Since(start), "status")
	}
	return testResult{
		Status:     "delivered",
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func failedTest(duration time.Duration, code string) testResult {
	return testResult{
		Status:     "failed",
		DurationMs: duration.Milliseconds(),
		ErrorCode:  &code,
	}
}
