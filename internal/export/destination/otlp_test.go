package destination

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func loopbackTestPolicy() *egress.Policy {
	return &egress.Policy{
		Strict:          true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
}

func TestOTLPTracesSpecAndStreamValidation(t *testing.T) {
	kind, err := Lookup(contract.CreateExportSinkRequestTypeOtlpTraces, contract.CreateExportSinkRequestFormatOtlp)
	if err != nil {
		t.Fatalf("Lookup(otlp_traces, otlp): %v", err)
	}
	if _, err := ParseSpec(contract.CreateExportSinkRequestTypeOtlpTraces, contract.CreateExportSinkRequestFormatOtlp, nil); err != nil {
		t.Fatalf("ParseSpec(otlp_traces, otlp): %v", err)
	}
	if _, err := Lookup(contract.CreateExportSinkRequestTypeOtlpTraces, contract.CreateExportSinkRequestFormatJson); err == nil {
		t.Error("expected Lookup(otlp_traces, json) to fail")
	}
	if _, err := ParseSpec(contract.CreateExportSinkRequestTypeOtlpTraces, contract.CreateExportSinkRequestFormatOtlp, json.RawMessage(`{"unknown":1}`)); err == nil {
		t.Error("expected unknown settings to fail")
	}

	validStreams := []Stream{
		RequestsStream,
		AttemptsStream,
		GuardrailDecisionsStream,
		TraceSpansStream,
	}
	if err := kind.ValidateStreams(validStreams); err != nil {
		t.Fatalf("expected trace-compatible streams to pass: %v", err)
	}

	for _, bad := range []Stream{
		FOCUSStream,
		MeteringStream,
		contract.CreateExportSinkRequestStreamsUsageRollups,
		contract.CreateExportSinkRequestStreamsAudit,
		contract.CreateExportSinkRequestStreamsRuns,
	} {
		if err := kind.ValidateStreams([]Stream{RequestsStream, bad}); err == nil {
			t.Errorf("expected stream %q to be rejected for otlp_traces", bad)
		}
	}

	spec, _ := ParseSpec(contract.CreateExportSinkRequestTypeOtlpTraces, contract.CreateExportSinkRequestFormatOtlp, nil)
	if err := ValidateCredential(spec, []byte(`{"headers":{"DD-API-KEY":"secret"}}`)); err != nil {
		t.Fatalf("valid header credential failed: %v", err)
	}
	if err := ValidateCredential(spec, []byte(`{"signing_secret":"not-allowed-here"}`)); err == nil {
		t.Error("expected non-header credential field to be rejected")
	}
}

func TestOTLPTracesSpanMappingAndDelivery(t *testing.T) {
	const (
		traceHex     = "0102030405060708090a0b0c0d0e0f10"
		clientSpanID = "1112131415161718"
		parentSpanID = "2122232425262728"
		requestID    = "11111111-1111-4111-8111-111111111111"
		attemptID    = "22222222-2222-4222-8222-222222222222"
	)

	var received []*coltracepb.ExportTraceServiceRequest
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		var req coltracepb.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received = append(received, &req)
		encoded, _ := proto.Marshal(&coltracepb.ExportTraceServiceResponse{})
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(encoded)
	}))
	defer server.Close()

	spec, err := ParseSpec(contract.CreateExportSinkRequestTypeOtlpTraces, contract.CreateExportSinkRequestFormatOtlp, nil)
	if err != nil {
		t.Fatal(err)
	}
	target, err := Load("sink-1", server.URL+"/v1/traces", spec, []byte(`{"headers":{"Authorization":"Bearer trace-token"}}`))
	if err != nil {
		t.Fatal(err)
	}
	sender := NewSender(loopbackTestPolicy(), func(string) string { return "" }, "inst-42")
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	records := []Record{
		{
			ID:     "evt-req",
			Stream: "requests",
			At:     now,
			Data: json.RawMessage(`{
				"version": 1,
				"event_id": "evt-req",
				"stream": "requests",
				"source_id": "` + requestID + `",
				"route": "chat-prod",
				"outcome": "success",
				"occurred_at": "2026-12-24T15:00:01Z",
				"data": {
					"id": "` + requestID + `",
					"trace_id": "` + traceHex + `",
					"route_slug": "chat-prod",
					"operation": "chat",
					"surface": "openai",
					"provider_name": "openai",
					"request_model": "gpt-4o",
					"response_model": "gpt-4o-2024-08-06",
					"input_tokens": 120,
					"output_tokens": 45,
					"started_at": "2026-12-24T15:00:00Z",
					"completed_at": "2026-12-24T15:00:01Z",
					"status_code": 200,
					"attempt_count": 1
				}
			}`),
		},
		{
			ID:     "evt-att",
			Stream: "attempts",
			At:     now,
			Data: json.RawMessage(`{
				"version": 1,
				"event_id": "evt-att",
				"stream": "attempts",
				"source_id": "` + attemptID + `",
				"route": "chat-prod",
				"outcome": "success",
				"occurred_at": "2026-12-24T15:00:00.8Z",
				"data": {
					"id": "` + attemptID + `",
					"request_id": "` + requestID + `",
					"trace_id": "` + traceHex + `",
					"ordinal": 1,
					"provider_name": "openai",
					"upstream_model": "gpt-4o-2024-08-06",
					"operation": "chat",
					"input_tokens": 120,
					"output_tokens": 45,
					"started_at": "2026-12-24T15:00:00.1Z",
					"completed_at": "2026-12-24T15:00:00.8Z",
					"status_code": 200
				}
			}`),
		},
		{
			ID:     "evt-guard",
			Stream: "guardrail_decisions",
			At:     now,
			Data: json.RawMessage(`{
				"version": 1,
				"event_id": "evt-guard",
				"stream": "guardrail_decisions",
				"source_id": "` + requestID + `",
				"route": "chat-prod",
				"outcome": "failure",
				"occurred_at": "2026-12-24T15:00:00.05Z",
				"data": {
					"request_id": "` + requestID + `",
					"trace_id": "` + traceHex + `",
					"decisions": [{"name": "pii", "action": "block"}]
				}
			}`),
		},
		{
			ID:     "evt-client",
			Stream: "trace_spans",
			At:     now,
			Data: json.RawMessage(`{
				"version": 1,
				"event_id": "evt-client",
				"stream": "trace_spans",
				"source_id": "33333333-3333-4333-8333-333333333333",
				"route": "chat-prod",
				"occurred_at": "2026-12-24T15:00:00.5Z",
				"data": {
					"id": "33333333-3333-4333-8333-333333333333",
					"trace_id": "` + traceHex + `",
					"span_id": "` + clientSpanID + `",
					"parent_span_id": "` + parentSpanID + `",
					"started_nanos": 1766588400200000000,
					"ended_nanos": 1766588400500000000,
					"category": "tool_call",
					"status": "ok",
					"evidence_origin": "client_asserted",
					"attributes": {"tool.name": "search", "tool.retries": 2}
				}
			}`),
		},
	}

	for _, rec := range records {
		if err := sender.Send(t.Context(), target, rec); err != nil {
			t.Fatalf("Send(%s): %v", rec.Stream, err)
		}
	}

	if gotAuth != "Bearer trace-token" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if len(received) != 4 {
		t.Fatalf("expected 4 trace requests, got %d", len(received))
	}

	wantTraceID, _ := hex.DecodeString(traceHex)
	reqSpan := received[0].ResourceSpans[0].ScopeSpans[0].Spans[0]
	attSpan := received[1].ResourceSpans[0].ScopeSpans[0].Spans[0]
	guardSpan := received[2].ResourceSpans[0].ScopeSpans[0].Spans[0]
	clientSpan := received[3].ResourceSpans[0].ScopeSpans[0].Spans[0]

	for name, span := range map[string]*tracepb.Span{
		"request": reqSpan, "attempt": attSpan, "guardrail": guardSpan, "client": clientSpan,
	} {
		if !bytes.Equal(span.TraceId, wantTraceID) {
			t.Errorf("%s trace_id = %x, want %x", name, span.TraceId, wantTraceID)
		}
		if len(span.SpanId) != 8 {
			t.Errorf("%s span_id length = %d, want 8", name, len(span.SpanId))
		}
	}

	// Verify parent-child nesting under the root request span.
	if len(reqSpan.ParentSpanId) != 0 {
		t.Errorf("request span should have no parent_span_id, got %x", reqSpan.ParentSpanId)
	}
	if !bytes.Equal(attSpan.ParentSpanId, reqSpan.SpanId) {
		t.Errorf("attempt parent_span_id %x != request span_id %x", attSpan.ParentSpanId, reqSpan.SpanId)
	}
	if !bytes.Equal(guardSpan.ParentSpanId, reqSpan.SpanId) {
		t.Errorf("guardrail parent_span_id %x != request span_id %x", guardSpan.ParentSpanId, reqSpan.SpanId)
	}

	// Verify client trace_spans preserved exact span_id, parent_span_id, nanos, status, and attributes.
	wantClientSpanID, _ := hex.DecodeString(clientSpanID)
	wantParentSpanID, _ := hex.DecodeString(parentSpanID)
	if !bytes.Equal(clientSpan.SpanId, wantClientSpanID) {
		t.Errorf("client span_id = %x, want %x", clientSpan.SpanId, wantClientSpanID)
	}
	if !bytes.Equal(clientSpan.ParentSpanId, wantParentSpanID) {
		t.Errorf("client parent_span_id = %x, want %x", clientSpan.ParentSpanId, wantParentSpanID)
	}
	if clientSpan.StartTimeUnixNano != 1766588400200000000 || clientSpan.EndTimeUnixNano != 1766588400500000000 {
		t.Errorf("client nanos = (%d, %d)", clientSpan.StartTimeUnixNano, clientSpan.EndTimeUnixNano)
	}
	if clientSpan.Status.GetCode() != tracepb.Status_STATUS_CODE_OK {
		t.Errorf("client status = %v", clientSpan.Status)
	}
	clientAttrs := attrMap(clientSpan.Attributes)
	if clientAttrs["olp.span.category"].GetStringValue() != "tool_call" {
		t.Errorf("olp.span.category = %v", clientAttrs["olp.span.category"])
	}
	if clientAttrs["tool.name"].GetStringValue() != "search" || clientAttrs["tool.retries"].GetIntValue() != 2 {
		t.Errorf("client custom attributes = %v, %v", clientAttrs["tool.name"], clientAttrs["tool.retries"])
	}

	// Verify GenAI & OLP attributes on request and attempt spans.
	reqAttrs := attrMap(reqSpan.Attributes)
	for key, want := range map[string]string{
		"gen_ai.operation.name": "chat",
		"gen_ai.provider.name":  "openai",
		"gen_ai.request.model":  "gpt-4o",
		"gen_ai.response.model": "gpt-4o-2024-08-06",
		"olp.event_id":          "evt-req",
		"olp.stream":            "requests",
		"olp.route_slug":        "chat-prod",
		"olp.installation_id":   "inst-42",
	} {
		if got := reqAttrs[key].GetStringValue(); got != want {
			t.Errorf("request attr %s = %q, want %q", key, got, want)
		}
	}
	if reqAttrs["gen_ai.usage.input_tokens"].GetIntValue() != 120 || reqAttrs["gen_ai.usage.output_tokens"].GetIntValue() != 45 {
		t.Errorf("request token attrs = (%v, %v)", reqAttrs["gen_ai.usage.input_tokens"], reqAttrs["gen_ai.usage.output_tokens"])
	}
	if reqSpan.Status.GetCode() != tracepb.Status_STATUS_CODE_OK {
		t.Errorf("request status = %v", reqSpan.Status)
	}

	attAttrs := attrMap(attSpan.Attributes)
	if attAttrs["gen_ai.provider.name"].GetStringValue() != "openai" || attAttrs["gen_ai.response.model"].GetStringValue() != "gpt-4o-2024-08-06" {
		t.Errorf("attempt gen_ai attrs = (%v, %v)", attAttrs["gen_ai.provider.name"], attAttrs["gen_ai.response.model"])
	}
	if attAttrs["gen_ai.usage.input_tokens"].GetIntValue() != 120 || attAttrs["gen_ai.usage.output_tokens"].GetIntValue() != 45 {
		t.Errorf("attempt token attrs = (%v, %v)", attAttrs["gen_ai.usage.input_tokens"], attAttrs["gen_ai.usage.output_tokens"])
	}

	// Verify guardrail error status when blocked.
	if guardSpan.Status.GetCode() != tracepb.Status_STATUS_CODE_ERROR {
		t.Errorf("guardrail status = %v, want ERROR", guardSpan.Status)
	}
}

func TestOTLPTracesRejectedAndMalformedResponses(t *testing.T) {
	spec, err := ParseSpec(contract.CreateExportSinkRequestTypeOtlpTraces, contract.CreateExportSinkRequestFormatOtlp, nil)
	if err != nil {
		t.Fatal(err)
	}
	sender := NewSender(loopbackTestPolicy(), func(string) string { return "" }, "inst-1")
	rec := Record{ID: "evt-1", Stream: "requests", At: time.Now().UTC(), Data: json.RawMessage(`{"data":{"id":"req-1"}}`)}

	t.Run("partial success rejected spans returns otlp_rejected", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			encoded, _ := proto.Marshal(&coltracepb.ExportTraceServiceResponse{
				PartialSuccess: &coltracepb.ExportTracePartialSuccess{RejectedSpans: 1, ErrorMessage: "invalid span"},
			})
			w.Header().Set("Content-Type", "application/x-protobuf")
			_, _ = w.Write(encoded)
		}))
		defer server.Close()

		target, err := Load("sink-1", server.URL+"/v1/traces", spec, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = sender.Send(t.Context(), target, rec)
		if DeliveryErrorCode(err) != "otlp_rejected" || !DeliveryRejected(err) {
			t.Fatalf("expected rejected otlp_rejected SendError, got %v", err)
		}
	})

	t.Run("invalid protobuf response returns otlp_response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("not-a-protobuf-response"))
		}))
		defer server.Close()

		target, err := Load("sink-1", server.URL+"/v1/traces", spec, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = sender.Send(t.Context(), target, rec)
		if DeliveryErrorCode(err) != "otlp_response" || DeliveryRejected(err) {
			t.Fatalf("expected non-rejected otlp_response SendError, got %v", err)
		}
	})

	t.Run("oversized response returns otlp_response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(bytes.Repeat([]byte("a"), maxDeliveryResponseBytes+1))
		}))
		defer server.Close()

		target, err := Load("sink-1", server.URL+"/v1/traces", spec, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = sender.Send(t.Context(), target, rec)
		if DeliveryErrorCode(err) != "otlp_response" || DeliveryRejected(err) {
			t.Fatalf("expected non-rejected otlp_response SendError, got %v", err)
		}
	})
}

func TestOTLPLogsHeaderValidation(t *testing.T) {
	spec, err := ParseSpec(contract.CreateExportSinkRequestTypeOtlpLogs, contract.CreateExportSinkRequestFormatOtlp, nil)
	if err != nil {
		t.Fatalf("ParseSpec(otlp_logs, otlp): %v", err)
	}
	if err := ValidateCredential(spec, []byte(`{"headers":{"DD-API-KEY":"secret"}}`)); err != nil {
		t.Fatalf("valid header credential failed: %v", err)
	}
	if err := ValidateCredential(spec, []byte(`{"signing_secret":"not-allowed-here"}`)); err == nil || !strings.Contains(err.Error(), "otlp_logs credentials carry only headers") {
		t.Fatalf("expected otlp_logs header-only credential error, got %v", err)
	}
	if err := ValidateCredential(spec, []byte(`{"headers":{"Bad Header":"secret"}}`)); err == nil {
		t.Error("expected invalid header name to be rejected")
	}
	if err := ValidateCredential(spec, []byte(`{"headers":{"X-Test":"bad\r\nvalue"}}`)); err == nil {
		t.Error("expected invalid header value to be rejected")
	}

	traceSpec, err := ParseSpec(contract.CreateExportSinkRequestTypeOtlpTraces, contract.CreateExportSinkRequestFormatOtlp, nil)
	if err != nil {
		t.Fatalf("ParseSpec(otlp_traces, otlp): %v", err)
	}
	if err := ValidateCredential(traceSpec, []byte(`{"signing_secret":"not-allowed-here"}`)); err == nil || !strings.Contains(err.Error(), "otlp_traces credentials carry only headers") {
		t.Fatalf("expected otlp_traces header-only credential error, got %v", err)
	}
}

func TestOTLPLogsRejectedAndMalformedResponses(t *testing.T) {
	spec, err := ParseSpec(contract.CreateExportSinkRequestTypeOtlpLogs, contract.CreateExportSinkRequestFormatOtlp, nil)
	if err != nil {
		t.Fatal(err)
	}
	sender := NewSender(loopbackTestPolicy(), func(string) string { return "" }, "inst-1")
	rec := Record{ID: "evt-1", Stream: "requests", At: time.Now().UTC(), Data: json.RawMessage(`{"event":"test"}`)}

	t.Run("partial success rejected log records returns otlp_rejected", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			encoded, _ := proto.Marshal(&collogspb.ExportLogsServiceResponse{
				PartialSuccess: &collogspb.ExportLogsPartialSuccess{RejectedLogRecords: 1, ErrorMessage: "invalid log"},
			})
			w.Header().Set("Content-Type", "application/x-protobuf")
			_, _ = w.Write(encoded)
		}))
		defer server.Close()

		target, err := Load("sink-1", server.URL+"/v1/logs", spec, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = sender.Send(t.Context(), target, rec)
		if DeliveryErrorCode(err) != "otlp_rejected" || !DeliveryRejected(err) {
			t.Fatalf("expected rejected otlp_rejected SendError, got %v", err)
		}
	})

	t.Run("invalid protobuf response returns otlp_response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("not-a-protobuf-response"))
		}))
		defer server.Close()

		target, err := Load("sink-1", server.URL+"/v1/logs", spec, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = sender.Send(t.Context(), target, rec)
		if DeliveryErrorCode(err) != "otlp_response" || DeliveryRejected(err) {
			t.Fatalf("expected non-rejected otlp_response SendError, got %v", err)
		}
	})

	t.Run("oversized response returns otlp_response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(bytes.Repeat([]byte("a"), maxDeliveryResponseBytes+1))
		}))
		defer server.Close()

		target, err := Load("sink-1", server.URL+"/v1/logs", spec, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = sender.Send(t.Context(), target, rec)
		if DeliveryErrorCode(err) != "otlp_response" || DeliveryRejected(err) {
			t.Fatalf("expected non-rejected otlp_response SendError, got %v", err)
		}
	})
}

func attrMap(attrs []*commonpb.KeyValue) map[string]*commonpb.AnyValue {
	out := make(map[string]*commonpb.AnyValue, len(attrs))
	for _, kv := range attrs {
		out[kv.Key] = kv.Value
	}
	return out
}
