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
		clientRowID  = "33333333-3333-4333-8333-333333333333"
		projectID    = "44444444-4444-4444-8444-444444444444"
		providerID   = "55555555-5555-4555-8555-555555555555"
		runtimeGenID = "66666666-6666-4666-8666-666666666666"
		apiKeyID     = "77777777-7777-4777-8777-777777777777"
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

	// Fixtures match the exact JSON shapes emitted by olp.export_request_streams()
	// (requests, attempts, guardrail_decisions) and olp.export_client_trace_span()
	// (trace_spans) wrapped in nextRecordSQL's export envelope.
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
				"project_id": "` + projectID + `",
				"route": "chat-prod",
				"outcome": "success",
				"occurred_at": "2026-12-24T15:00:01Z",
				"data": {
					"id": "` + requestID + `",
					"runtime_generation_id": "` + runtimeGenID + `",
					"api_key_id": "` + apiKeyID + `",
					"route_slug": "chat-prod",
					"operation": "generation",
					"surface": "openai",
					"started_at": "2026-12-24T15:00:00Z",
					"completed_at": "2026-12-24T15:00:01Z",
					"status_code": 200,
					"error_class": null,
					"total_latency_ms": 1000,
					"first_byte_ms": 120,
					"attempt_count": 1,
					"created_at": "2026-12-24T15:00:01Z",
					"budget_group_id": null,
					"attribution": {},
					"origin": "caller",
					"parent_request_id": null,
					"end_user_digest": "",
					"budget_boundary": "",
					"payload_captured": false,
					"guardrail_decisions": [],
					"evaluator_guardrail_id": null,
					"cache_result": null,
					"cache_lookup_reason": null,
					"trace_id": "` + traceHex + `",
					"provider_kind": "bedrock",
					"provider_name": "prod-bedrock-us-east",
					"input_tokens": 120,
					"output_tokens": 45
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
				"project_id": "` + projectID + `",
				"route": "chat-prod",
				"outcome": "success",
				"occurred_at": "2026-12-24T15:00:00.8Z",
				"data": {
					"id": "` + attemptID + `",
					"request_id": "` + requestID + `",
					"request_started_at": "2026-12-24T15:00:00Z",
					"ordinal": 1,
					"provider_id": "` + providerID + `",
					"upstream_model": "anthropic.claude-3-7-sonnet-20250219-v1:0",
					"started_at": "2026-12-24T15:00:00.1Z",
					"completed_at": "2026-12-24T15:00:00.8Z",
					"status_code": 200,
					"error_class": null,
					"committed": true,
					"latency_ms": 700,
					"first_byte_ms": 110,
					"routing": {"strategy": "weighted"},
					"guardrail_decisions": [],
					"provider_request_id": "req_bedrock_123",
					"trace_id": "` + traceHex + `",
					"provider_kind": "bedrock",
					"provider_name": "prod-bedrock-us-east",
					"operation": "generation",
					"input_tokens": 120,
					"output_tokens": 45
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
				"project_id": "` + projectID + `",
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
				"source_id": "` + clientRowID + `",
				"project_id": "` + projectID + `",
				"route": "chat-prod",
				"outcome": "",
				"occurred_at": "2026-12-24T15:00:00.5Z",
				"data": {
					"id": "` + clientRowID + `",
					"project_id": "` + projectID + `",
					"trace_id": "` + traceHex + `",
					"span_id": "` + clientSpanID + `",
					"parent_span_id": "` + parentSpanID + `",
					"run_id": null,
					"attempt_id": null,
					"started_nanos": 1766588400200000000,
					"ended_nanos": 1766588400500000000,
					"category": "execute_tool",
					"status": 1,
					"attributes": {"tool.name": "search", "tool.retries": 2},
					"evidence_origin": "client_asserted"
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

	// Verify client trace_spans preserved exact span_id, parent_span_id, nanos, numeric status, and attributes.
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
		t.Errorf("client status = %v, want OK", clientSpan.Status)
	}
	clientAttrs := attrMap(clientSpan.Attributes)
	if clientAttrs["olp.span.category"].GetStringValue() != "execute_tool" {
		t.Errorf("olp.span.category = %v", clientAttrs["olp.span.category"])
	}
	if clientAttrs["tool.name"].GetStringValue() != "search" || clientAttrs["tool.retries"].GetIntValue() != 2 {
		t.Errorf("client custom attributes = %v, %v", clientAttrs["tool.name"], clientAttrs["tool.retries"])
	}

	// Verify canonical GenAI & OLP attributes on request and attempt spans.
	if reqSpan.Name != "chat chat-prod" {
		t.Errorf("request span name = %q, want %q", reqSpan.Name, "chat chat-prod")
	}
	reqAttrs := attrMap(reqSpan.Attributes)
	for key, want := range map[string]string{
		"gen_ai.operation.name": "chat",
		"gen_ai.provider.name":  "aws.bedrock",
		"gen_ai.request.model":  "chat-prod",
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
	if reqSpan.Status.GetCode() != tracepb.Status_STATUS_CODE_UNSET {
		t.Errorf("request status = %v, want UNSET", reqSpan.Status)
	}
	if attSpan.Status.GetCode() != tracepb.Status_STATUS_CODE_UNSET {
		t.Errorf("attempt status = %v, want UNSET", attSpan.Status)
	}

	if attSpan.Name != "chat anthropic.claude-3-7-sonnet-20250219-v1:0" {
		t.Errorf("attempt span name = %q", attSpan.Name)
	}
	attAttrs := attrMap(attSpan.Attributes)
	for key, want := range map[string]string{
		"gen_ai.operation.name": "chat",
		"gen_ai.provider.name":  "aws.bedrock",
		"gen_ai.request.model":  "anthropic.claude-3-7-sonnet-20250219-v1:0",
		"gen_ai.response.model": "anthropic.claude-3-7-sonnet-20250219-v1:0",
		"gen_ai.response.id":    "req_bedrock_123",
	} {
		if got := attAttrs[key].GetStringValue(); got != want {
			t.Errorf("attempt attr %s = %q, want %q", key, got, want)
		}
	}
	if attAttrs["gen_ai.usage.input_tokens"].GetIntValue() != 120 || attAttrs["gen_ai.usage.output_tokens"].GetIntValue() != 45 {
		t.Errorf("attempt token attrs = (%v, %v)", attAttrs["gen_ai.usage.input_tokens"], attAttrs["gen_ai.usage.output_tokens"])
	}

	// Verify guardrail error status when blocked.
	if guardSpan.Status.GetCode() != tracepb.Status_STATUS_CODE_ERROR {
		t.Errorf("guardrail status = %v, want ERROR", guardSpan.Status)
	}
}

func TestClientTraceSpanStatusDecoding(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		status   string
		wantCode tracepb.Status_StatusCode
		wantErr  bool
	}{
		{name: "numeric unset", status: `0`, wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "numeric ok", status: `1`, wantCode: tracepb.Status_STATUS_CODE_OK},
		{name: "numeric error", status: `2`, wantCode: tracepb.Status_STATUS_CODE_ERROR},
		{name: "string unset", status: `"unset"`, wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "string ok", status: `"ok"`, wantCode: tracepb.Status_STATUS_CODE_OK},
		{name: "string error", status: `"error"`, wantCode: tracepb.Status_STATUS_CODE_ERROR},
		{name: "string uppercase ok", status: `"OK"`, wantCode: tracepb.Status_STATUS_CODE_OK},
		{name: "null status", status: `null`, wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "invalid array status", status: `[1]`, wantErr: true},
		{name: "invalid bool status", status: `true`, wantErr: true},
		{name: "invalid float status", status: `1.5`, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := Record{
				ID:     "evt-client",
				Stream: "trace_spans",
				At:     now,
				Data: json.RawMessage(`{
					"version": 1,
					"event_id": "evt-client",
					"stream": "trace_spans",
					"source_id": "33333333-3333-4333-8333-333333333333",
					"project_id": "44444444-4444-4444-8444-444444444444",
					"route": "chat-prod",
					"outcome": "",
					"occurred_at": "2026-12-24T15:00:00.5Z",
					"data": {
						"id": "33333333-3333-4333-8333-333333333333",
						"project_id": "44444444-4444-4444-8444-444444444444",
						"trace_id": "0102030405060708090a0b0c0d0e0f10",
						"span_id": "1112131415161718",
						"parent_span_id": null,
						"run_id": null,
						"attempt_id": null,
						"started_nanos": 1766588400200000000,
						"ended_nanos": 1766588400500000000,
						"category": "chat",
						"status": ` + tc.status + `,
						"attributes": {},
						"evidence_origin": "client_asserted"
					}
				}`),
			}
			span, err := buildTraceSpan("inst-1", rec)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected decode error for status %s, got span %+v", tc.status, span)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for status %s: %v", tc.status, err)
			}
			if got := span.Status.GetCode(); got != tc.wantCode {
				t.Errorf("status code = %v, want %v", got, tc.wantCode)
			}
		})
	}
}

func TestOTLPTracesCanonicalGenAIMapping(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	providerCases := []struct {
		kind string
		name string
		want string
	}{
		{kind: "openai", name: "openai-prod", want: "openai"},
		{kind: "anthropic", name: "claude-main", want: "anthropic"},
		{kind: "bedrock", name: "bedrock-us-east", want: "aws.bedrock"},
		{kind: "vertex_ai", name: "vertex-eu", want: "gcp.vertex_ai"},
		{kind: "gemini", name: "gemini-key", want: "gcp.gemini"},
		{kind: "azure_openai", name: "azure-eastus", want: "azure.ai.openai"},
		{kind: "watsonx", name: "ibm-prod", want: "ibm.watsonx.ai"},
		{kind: "sagemaker", name: "sm-endpoint", want: "aws.sagemaker"},
		{kind: "openai_compatible", name: "groq", want: "groq"},
		{kind: "openai_compatible", name: "", want: "openai_compatible"},
	}

	for _, tc := range providerCases {
		t.Run("provider_"+tc.kind+"_"+tc.name, func(t *testing.T) {
			rec := Record{
				ID:     "evt-att",
				Stream: "attempts",
				At:     now,
				Data: json.RawMessage(`{
					"version": 1,
					"event_id": "evt-att",
					"stream": "attempts",
					"source_id": "22222222-2222-4222-8222-222222222222",
					"route": "chat-prod",
					"outcome": "success",
					"occurred_at": "2026-12-24T15:00:00.8Z",
					"data": {
						"id": "22222222-2222-4222-8222-222222222222",
						"request_id": "11111111-1111-4111-8111-111111111111",
						"provider_id": "55555555-5555-4555-8555-555555555555",
						"provider_kind": "` + tc.kind + `",
						"provider_name": "` + tc.name + `",
						"upstream_model": "model-1",
						"operation": "generation",
						"status_code": 200
					}
				}`),
			}
			span, err := buildTraceSpan("inst-1", rec)
			if err != nil {
				t.Fatalf("buildTraceSpan: %v", err)
			}
			attrs := attrMap(span.Attributes)
			if got := attrs["gen_ai.provider.name"].GetStringValue(); got != tc.want {
				t.Errorf("gen_ai.provider.name = %q, want %q", got, tc.want)
			}
		})
	}

	opCases := []struct {
		raw  string
		want string
	}{
		{raw: "generation", want: "chat"},
		{raw: "chat", want: "chat"},
		{raw: "embeddings", want: "embeddings"},
		{raw: "text_completion", want: "text_completion"},
		{raw: "rerank", want: "rerank"},
	}

	for _, tc := range opCases {
		t.Run("operation_"+tc.raw, func(t *testing.T) {
			rec := Record{
				ID:     "evt-req",
				Stream: "requests",
				At:     now,
				Data: json.RawMessage(`{
					"version": 1,
					"event_id": "evt-req",
					"stream": "requests",
					"source_id": "11111111-1111-4111-8111-111111111111",
					"route": "route-1",
					"outcome": "success",
					"occurred_at": "2026-12-24T15:00:01Z",
					"data": {
						"id": "11111111-1111-4111-8111-111111111111",
						"route_slug": "route-1",
						"operation": "` + tc.raw + `",
						"status_code": 200
					}
				}`),
			}
			span, err := buildTraceSpan("inst-1", rec)
			if err != nil {
				t.Fatalf("buildTraceSpan: %v", err)
			}
			attrs := attrMap(span.Attributes)
			if got := attrs["gen_ai.operation.name"].GetStringValue(); got != tc.want {
				t.Errorf("gen_ai.operation.name = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOTLPTracesOmitsProviderUUIDFallback(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	t.Run("attempt without provider metadata omits gen_ai.provider.name", func(t *testing.T) {
		rec := Record{
			ID:     "evt-att-legacy",
			Stream: "attempts",
			At:     now,
			Data: json.RawMessage(`{
				"version": 1,
				"event_id": "evt-att-legacy",
				"stream": "attempts",
				"source_id": "22222222-2222-4222-8222-222222222222",
				"route": "chat-prod",
				"outcome": "success",
				"occurred_at": "2026-12-24T15:00:00.8Z",
				"data": {
					"id": "22222222-2222-4222-8222-222222222222",
					"request_id": "11111111-1111-4111-8111-111111111111",
					"provider_id": "55555555-5555-4555-8555-555555555555",
					"provider_kind": null,
					"provider_name": null,
					"upstream_model": "gpt-4o",
					"input_tokens": null,
					"output_tokens": null,
					"status_code": 200
				}
			}`),
		}
		span, err := buildTraceSpan("inst-1", rec)
		if err != nil {
			t.Fatalf("buildTraceSpan: %v", err)
		}
		attrs := attrMap(span.Attributes)
		if v, exists := attrs["gen_ai.provider.name"]; exists {
			t.Errorf("expected gen_ai.provider.name to be omitted, got %v", v)
		}
		if v, exists := attrs["gen_ai.usage.input_tokens"]; exists {
			t.Errorf("expected gen_ai.usage.input_tokens to be omitted, got %v", v)
		}
		if v, exists := attrs["gen_ai.usage.output_tokens"]; exists {
			t.Errorf("expected gen_ai.usage.output_tokens to be omitted, got %v", v)
		}
	})

	t.Run("request without provider metadata or with UUID provider omits gen_ai.provider.name", func(t *testing.T) {
		rec := Record{
			ID:     "evt-req-legacy",
			Stream: "requests",
			At:     now,
			Data: json.RawMessage(`{
				"version": 1,
				"event_id": "evt-req-legacy",
				"stream": "requests",
				"source_id": "11111111-1111-4111-8111-111111111111",
				"route": "chat-prod",
				"outcome": "success",
				"occurred_at": "2026-12-24T15:00:01Z",
				"data": {
					"id": "11111111-1111-4111-8111-111111111111",
					"route_slug": "chat-prod",
					"operation": "generation",
					"provider_id": "55555555-5555-4555-8555-555555555555",
					"provider_name": "55555555-5555-4555-8555-555555555555",
					"input_tokens": null,
					"output_tokens": null,
					"status_code": 200
				}
			}`),
		}
		span, err := buildTraceSpan("inst-1", rec)
		if err != nil {
			t.Fatalf("buildTraceSpan: %v", err)
		}
		attrs := attrMap(span.Attributes)
		if v, exists := attrs["gen_ai.provider.name"]; exists {
			t.Errorf("expected gen_ai.provider.name to be omitted, got %v", v)
		}
		if got := attrs["gen_ai.operation.name"].GetStringValue(); got != "chat" {
			t.Errorf("gen_ai.operation.name = %q, want %q", got, "chat")
		}
	})
}

func TestOTLPTracesDecodeErrors(t *testing.T) {
	spec, err := ParseSpec(contract.CreateExportSinkRequestTypeOtlpTraces, contract.CreateExportSinkRequestFormatOtlp, nil)
	if err != nil {
		t.Fatal(err)
	}
	sender := NewSender(loopbackTestPolicy(), func(string) string { return "" }, "inst-1")
	target, err := Load("sink-1", "http://127.0.0.1:1/v1/traces", spec, nil)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		stream string
		data   string
	}{
		{name: "malformed envelope", stream: "requests", data: `{not-json`},
		{name: "malformed request data", stream: "requests", data: `{"stream":"requests","data":{"status_code":"not-an-int"}}`},
		{name: "malformed attempt data", stream: "attempts", data: `{"stream":"attempts","data":{"ordinal":"bad"}}`},
		{name: "malformed client span status", stream: "trace_spans", data: `{"stream":"trace_spans","data":{"status":{"bad":1}}}`},
		{name: "malformed guardrail data", stream: "guardrail_decisions", data: `{"stream":"guardrail_decisions","data":{"decisions":"not-array"}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := Record{ID: "evt-bad", Stream: tc.stream, At: time.Now().UTC(), Data: json.RawMessage(tc.data)}
			if _, err := buildTraceSpan("inst-1", rec); err == nil {
				t.Fatalf("expected buildTraceSpan error for %s", tc.name)
			}
			err := sender.Send(t.Context(), target, rec)
			if DeliveryErrorCode(err) != "otlp_payload" || !DeliveryRejected(err) {
				t.Fatalf("expected permanent payload rejection for %s, got %v", tc.name, err)
			}
		})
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

func TestOTLPHTTPStatusClassification(t *testing.T) {
	sinkTypes := []struct {
		name     string
		sinkType Type
		path     string
	}{
		{name: "otlp_traces", sinkType: contract.CreateExportSinkRequestTypeOtlpTraces, path: "/v1/traces"},
		{name: "otlp_logs", sinkType: contract.CreateExportSinkRequestTypeOtlpLogs, path: "/v1/logs"},
	}

	cases := []struct {
		name           string
		status         int
		retryAfter     string
		wantRejected   bool
		wantRetryAfter time.Duration
	}{
		{name: "429 without retry-after is retryable", status: http.StatusTooManyRequests, wantRejected: false},
		{name: "429 with delta-seconds retry-after", status: http.StatusTooManyRequests, retryAfter: "120", wantRejected: false, wantRetryAfter: 120 * time.Second},
		{name: "429 caps retry-after at 3600s", status: http.StatusTooManyRequests, retryAfter: "7200", wantRejected: false, wantRetryAfter: 3600 * time.Second},
		{name: "429 ignores negative retry-after", status: http.StatusTooManyRequests, retryAfter: "-10", wantRejected: false, wantRetryAfter: 0},
		{name: "429 ignores malformed retry-after", status: http.StatusTooManyRequests, retryAfter: "soon", wantRejected: false, wantRetryAfter: 0},
		{name: "502 is retryable and ignores retry-after", status: http.StatusBadGateway, retryAfter: "120", wantRejected: false, wantRetryAfter: 0},
		{name: "503 without retry-after is retryable", status: http.StatusServiceUnavailable, wantRejected: false},
		{name: "503 with delta-seconds retry-after", status: http.StatusServiceUnavailable, retryAfter: "90", wantRejected: false, wantRetryAfter: 90 * time.Second},
		{name: "504 is retryable and ignores retry-after", status: http.StatusGatewayTimeout, retryAfter: "120", wantRejected: false, wantRetryAfter: 0},
		{name: "400 is rejected", status: http.StatusBadRequest, retryAfter: "120", wantRejected: true, wantRetryAfter: 0},
		{name: "401 is rejected", status: http.StatusUnauthorized, wantRejected: true},
		{name: "403 is rejected", status: http.StatusForbidden, wantRejected: true},
		{name: "404 is rejected", status: http.StatusNotFound, wantRejected: true},
		{name: "413 is rejected", status: http.StatusRequestEntityTooLarge, wantRejected: true},
		{name: "415 is rejected", status: http.StatusUnsupportedMediaType, wantRejected: true},
		{name: "500 is rejected", status: http.StatusInternalServerError, wantRejected: true},
		{name: "501 is rejected", status: http.StatusNotImplemented, wantRejected: true},
	}

	sender := NewSender(loopbackTestPolicy(), func(string) string { return "" }, "inst-1")
	rec := Record{ID: "evt-1", Stream: "requests", At: time.Now().UTC(), Data: json.RawMessage(`{"data":{"id":"req-1"}}`)}

	for _, st := range sinkTypes {
		t.Run(st.name, func(t *testing.T) {
			spec, err := ParseSpec(st.sinkType, contract.CreateExportSinkRequestFormatOtlp, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						if tc.retryAfter != "" {
							w.Header().Set("Retry-After", tc.retryAfter)
						}
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte("collector error body"))
					}))
					defer server.Close()

					target, err := Load("sink-1", server.URL+st.path, spec, nil)
					if err != nil {
						t.Fatal(err)
					}
					err = sender.Send(t.Context(), target, rec)
					if err == nil {
						t.Fatalf("expected error for HTTP %d, got nil", tc.status)
					}
					if got := DeliveryErrorCode(err); got != "status" {
						t.Errorf("DeliveryErrorCode = %q, want %q", got, "status")
					}
					if got := DeliveryRejected(err); got != tc.wantRejected {
						t.Errorf("DeliveryRejected = %v, want %v", got, tc.wantRejected)
					}
					if got := DeliveryRetryAfter(err); got != tc.wantRetryAfter {
						t.Errorf("DeliveryRetryAfter = %v, want %v", got, tc.wantRetryAfter)
					}
				})
			}
		})
	}
}

func TestParseOTLPRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	cases := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "empty", value: "", want: 0},
		{name: "zero seconds", value: "0", want: 0},
		{name: "positive delta-seconds", value: "180", want: 180 * time.Second},
		{name: "delta-seconds capped at 3600", value: "9000", want: 3600 * time.Second},
		{name: "negative delta-seconds ignored", value: "-30", want: 0},
		{name: "http-date in future", value: now.Add(5 * time.Minute).Format(http.TimeFormat), want: 5 * time.Minute},
		{name: "http-date beyond cap clamped to 3600s", value: now.Add(3 * time.Hour).Format(http.TimeFormat), want: 3600 * time.Second},
		{name: "http-date in past ignored", value: now.Add(-1 * time.Minute).Format(http.TimeFormat), want: 0},
		{name: "malformed header ignored", value: "not-a-valid-header", want: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseOTLPRetryAfter(tc.value, now); got != tc.want {
				t.Errorf("parseOTLPRetryAfter(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestHTTPSpanStatusByKind(t *testing.T) {
	intPtr := func(v int) *int { return &v }

	cases := []struct {
		name        string
		kind        tracepb.Span_SpanKind
		statusCode  *int
		errorClass  string
		outcome     string
		wantCode    tracepb.Status_StatusCode
		wantMessage string
	}{
		{name: "server 1xx unset", kind: tracepb.Span_SPAN_KIND_SERVER, statusCode: intPtr(101), outcome: "success", wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "server 2xx unset", kind: tracepb.Span_SPAN_KIND_SERVER, statusCode: intPtr(200), outcome: "success", wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "server 3xx unset", kind: tracepb.Span_SPAN_KIND_SERVER, statusCode: intPtr(302), outcome: "success", wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "server 2xx with mid-stream errorClass is error", kind: tracepb.Span_SPAN_KIND_SERVER, statusCode: intPtr(200), errorClass: "stream_interrupted", outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_ERROR, wantMessage: "stream_interrupted"},
		{name: "server 4xx unset", kind: tracepb.Span_SPAN_KIND_SERVER, statusCode: intPtr(400), outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "server 4xx with client errorClass stays unset", kind: tracepb.Span_SPAN_KIND_SERVER, statusCode: intPtr(429), errorClass: "rate_limited", outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "server 5xx is error", kind: tracepb.Span_SPAN_KIND_SERVER, statusCode: intPtr(500), outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_ERROR},
		{name: "server 5xx with errorClass preserves message", kind: tracepb.Span_SPAN_KIND_SERVER, statusCode: intPtr(503), errorClass: "upstream_unavailable", outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_ERROR, wantMessage: "upstream_unavailable"},
		{name: "client 1xx unset", kind: tracepb.Span_SPAN_KIND_CLIENT, statusCode: intPtr(100), outcome: "success", wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "client 2xx unset", kind: tracepb.Span_SPAN_KIND_CLIENT, statusCode: intPtr(200), outcome: "success", wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "client 3xx unset", kind: tracepb.Span_SPAN_KIND_CLIENT, statusCode: intPtr(304), outcome: "success", wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "client 2xx with errorClass is error", kind: tracepb.Span_SPAN_KIND_CLIENT, statusCode: intPtr(200), errorClass: "stream_interrupted", outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_ERROR, wantMessage: "stream_interrupted"},
		{name: "client 4xx is error", kind: tracepb.Span_SPAN_KIND_CLIENT, statusCode: intPtr(404), outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_ERROR},
		{name: "client 4xx with errorClass preserves message", kind: tracepb.Span_SPAN_KIND_CLIENT, statusCode: intPtr(429), errorClass: "rate_limited", outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_ERROR, wantMessage: "rate_limited"},
		{name: "client 5xx is error", kind: tracepb.Span_SPAN_KIND_CLIENT, statusCode: intPtr(502), errorClass: "bad_gateway", outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_ERROR, wantMessage: "bad_gateway"},
		{name: "nil status with errorClass is error", kind: tracepb.Span_SPAN_KIND_SERVER, errorClass: "timeout", outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_ERROR, wantMessage: "timeout"},
		{name: "nil status with failure outcome is error", kind: tracepb.Span_SPAN_KIND_CLIENT, outcome: "failure", wantCode: tracepb.Status_STATUS_CODE_ERROR},
		{name: "nil status with success outcome is unset", kind: tracepb.Span_SPAN_KIND_SERVER, outcome: "success", wantCode: tracepb.Status_STATUS_CODE_UNSET},
		{name: "nil status with empty outcome is unset", kind: tracepb.Span_SPAN_KIND_CLIENT, wantCode: tracepb.Status_STATUS_CODE_UNSET},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httpSpanStatus(tc.kind, tc.statusCode, tc.errorClass, tc.outcome)
			if got.GetCode() != tc.wantCode {
				t.Errorf("Code = %v, want %v", got.GetCode(), tc.wantCode)
			}
			if got.GetMessage() != tc.wantMessage {
				t.Errorf("Message = %q, want %q", got.GetMessage(), tc.wantMessage)
			}
		})
	}

	t.Run("buildTraceSpan wires span kind for request and attempt 4xx spans", func(t *testing.T) {
		now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
		reqSpan, err := buildTraceSpan("inst-1", Record{
			ID:     "evt-req-400",
			Stream: "requests",
			At:     now,
			Data:   json.RawMessage(`{"outcome":"failure","data":{"id":"req-1","status_code":400,"error_class":"invalid_request"}}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if reqSpan.Kind != tracepb.Span_SPAN_KIND_SERVER || reqSpan.Status.GetCode() != tracepb.Status_STATUS_CODE_UNSET {
			t.Errorf("request 400 span = (kind=%v, status=%v), want (SERVER, UNSET)", reqSpan.Kind, reqSpan.Status)
		}

		attSpan, err := buildTraceSpan("inst-1", Record{
			ID:     "evt-att-400",
			Stream: "attempts",
			At:     now,
			Data:   json.RawMessage(`{"outcome":"failure","data":{"id":"att-1","request_id":"req-1","status_code":400,"error_class":"invalid_request"}}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if attSpan.Kind != tracepb.Span_SPAN_KIND_CLIENT || attSpan.Status.GetCode() != tracepb.Status_STATUS_CODE_ERROR {
			t.Errorf("attempt 400 span = (kind=%v, status=%v), want (CLIENT, ERROR)", attSpan.Kind, attSpan.Status)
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
