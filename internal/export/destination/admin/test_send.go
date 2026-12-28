package admin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/export/destination"
)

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
	if !a.limiter.Allow(current.ID) {
		return httpkit.Reply{}, destination.TestRateLimitError()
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

func deliverTest(ctx context.Context, sender *destination.Sender, sink stored, spec destination.Spec, credential []byte, now time.Time) destination.TestResult {
	start := time.Now()
	if sender == nil {
		code := "endpoint"
		return destination.TestResult{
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
	return destination.TestResult{
		Status:     "delivered",
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func failedTestResult(duration time.Duration, err error) destination.TestResult {
	code := destination.DeliveryErrorCode(err)
	return destination.TestResult{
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
	data := json.RawMessage(`{"test":true,"event":"olp.export_sink.test","message":"Synthetic test event from OpenLLMProxy"}`)
	if sink.Type == contract.CreateExportSinkRequestTypeOtlpTraces {
		var traceID [16]byte
		var spanID [8]byte
		_, _ = rand.Read(traceID[:])
		_, _ = rand.Read(spanID[:])
		startedNanos := now.UnixNano()
		endedNanos := now.Add(time.Millisecond).UnixNano()
		traceData, err := json.Marshal(map[string]any{
			"trace_id":      hex.EncodeToString(traceID[:]),
			"span_id":       hex.EncodeToString(spanID[:]),
			"started_nanos": startedNanos,
			"ended_nanos":   endedNanos,
			"category":      "olp.export_sink.test",
			"status":        "ok",
			"attributes": map[string]any{
				"event":   "olp.export_sink.test",
				"message": "Synthetic test span from OpenLLMProxy",
			},
		})
		if err != nil {
			return destination.Record{}, err
		}
		data = traceData
	}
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
		Data:       data,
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
