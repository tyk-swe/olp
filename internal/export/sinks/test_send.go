package sinks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const maxTestResponseDrainSize = 65536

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
	if !a.limiter.Allow(current.ID) {
		return httpkit.Reply{}, destination.TestRateLimitError()
	}
	var secret []byte
	if credentialID != nil {
		if a.secrets.Keys == nil {
			code := "credential"
			return httpkit.OK(destination.TestResult{Status: "failed", DurationMs: 0, ErrorCode: &code}), nil
		}
		secret, err = a.secrets.Keys.Read(ctx, a.server.Pool, a.secrets.Installation, *credentialID, secrets.SinkCredential)
		if err != nil {
			code := "credential"
			return httpkit.OK(destination.TestResult{Status: "failed", DurationMs: 0, ErrorCode: &code}), nil
		}
		defer clear(secret)
	}
	result := deliverTest(ctx, a.egress, *current, secret, time.Now().UTC())
	return httpkit.OK(result), nil
}

func deliverTest(ctx context.Context, policy *egress.Policy, sink Definition, secret []byte, now time.Time) destination.TestResult {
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
	return destination.TestResult{
		Status:     "delivered",
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func failedTest(duration time.Duration, code string) destination.TestResult {
	return destination.TestResult{
		Status:     "failed",
		DurationMs: duration.Milliseconds(),
		ErrorCode:  &code,
	}
}
