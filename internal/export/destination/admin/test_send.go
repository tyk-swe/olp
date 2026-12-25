package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/export/destination"
)

const (
	testRateLimit  = 5
	testRateWindow = time.Minute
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

	if len(l.entries) > maxSinks {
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
	id, err := httpkit.IDParam(r, "export_sink_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	current, err := readStoredSink(ctx, a.server.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := RequireScope(ctx, a.server, a.server.Pool, p, current.ProjectID); err != nil {
		return httpkit.Reply{}, err
	}
	if !a.limiter.allow(current.ID) {
		return httpkit.Reply{}, problem.Fail(http.StatusTooManyRequests, "sink_test_rate_limit", "Wait a minute before sending another test to this sink.")
	}
	spec, err := destination.ParseSpec(current.Type, current.Format, current.Settings)
	if err != nil {
		return httpkit.Reply{}, err
	}
	credential, err := destination.ReadCredential(ctx, a.server.Pool, a.secrets.Keys, a.secrets.Installation, current.CredentialID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer clear(credential)

	result := deliverTest(ctx, a.sender, current, spec, credential, time.Now().UTC())
	return httpkit.OK(result), nil
}

func deliverTest(ctx context.Context, sender *destination.Sender, sink stored, spec destination.Spec, credential []byte, now time.Time) testResult {
	start := time.Now()
	if sender == nil {
		code := "endpoint"
		return testResult{
			Status:     "failed",
			DurationMs: time.Since(start).Milliseconds(),
			ErrorCode:  &code,
		}
	}
	target, err := destination.Load(sink.ID, sink.Destination, spec, credential)
	if err != nil {
		return failedTestResult(time.Since(start), err)
	}
	record, err := buildTestRecord(sink, now)
	if err != nil {
		return failedTestResult(time.Since(start), err)
	}
	sendCtx, cancel := context.WithTimeout(ctx, destination.DeliveryTimeout)
	defer cancel()
	if err := sender.Send(sendCtx, target, record); err != nil {
		return failedTestResult(time.Since(start), err)
	}
	return testResult{
		Status:     "delivered",
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func failedTestResult(duration time.Duration, err error) testResult {
	code := destination.DeliveryErrorCode(err)
	return testResult{
		Status:     "failed",
		DurationMs: duration.Milliseconds(),
		ErrorCode:  &code,
	}
}

func buildTestRecord(sink stored, now time.Time) (destination.Record, error) {
	testID := ids.New()
	streamName := "test"
	if len(sink.Streams) > 0 {
		streamName = string(sink.Streams[0])
	}
	now = now.UTC()
	payload, err := json.Marshal(struct {
		Version    int             `json:"version"`
		Test       bool            `json:"test"`
		Event      string          `json:"event"`
		EventID    string          `json:"event_id"`
		SourceID   string          `json:"source_id"`
		SinkID     string          `json:"sink_id"`
		ProjectID  *string         `json:"project_id,omitempty"`
		Stream     string          `json:"stream"`
		OccurredAt string          `json:"occurred_at"`
		Data       json.RawMessage `json:"data"`
	}{
		Version:    1,
		Test:       true,
		Event:      "olp.export_sink.test",
		EventID:    testID,
		SourceID:   testID,
		SinkID:     sink.ID,
		ProjectID:  sink.ProjectID,
		Stream:     streamName,
		OccurredAt: now.Format(time.RFC3339Nano),
		Data:       json.RawMessage(`{"test":true,"event":"olp.export_sink.test","message":"Synthetic test event from OpenLLMProxy"}`),
	})
	if err != nil {
		return destination.Record{}, err
	}
	return destination.Record{
		ID:        testID,
		Stream:    streamName,
		At:        now,
		Data:      payload,
		ObjectKey: "olp-test/" + now.Format(time.DateOnly) + "/" + testID + ".jsonl",
	}, nil
}
