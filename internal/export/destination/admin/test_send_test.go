package admin

import (
	"context"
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
	"google.golang.org/protobuf/proto"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func loopbackPolicy() *egress.Policy {
	return &egress.Policy{
		Strict:          true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
}

func TestDeliverTestHTTPSAndOTLP(t *testing.T) {
	t.Run("https json delivered with headers and signing secret", func(t *testing.T) {
		var gotAuth, gotSig, gotEventID string
		var gotBody []byte
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			gotSig = r.Header.Get("X-OLP-Signature")
			gotEventID = r.Header.Get("X-OLP-Event-ID")
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte("upstream secret body should never leak"))
		}))
		defer server.Close()

		sender := destination.NewSender(loopbackPolicy(), func(string) string { return "" }, "inst-1")
		spec, err := destination.ParseSpec(contract.CreateExportSinkRequestTypeHttps, contract.CreateExportSinkRequestFormatJson, nil)
		if err != nil {
			t.Fatal(err)
		}
		sink := stored{
			ID:          "00000000-0000-4000-8000-000000000001",
			Type:        contract.CreateExportSinkRequestTypeHttps,
			Format:      contract.CreateExportSinkRequestFormatJson,
			Destination: server.URL,
			Streams:     []destination.Stream{contract.CreateExportSinkRequestStreamsRequests},
		}
		cred := []byte(`{"signing_secret":"super-secret-signing-key-1234","headers":{"Authorization":"Bearer tok-123"}}`)
		result := deliverTest(t.Context(), sender, sink, spec, cred, time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))

		if result.Status != "delivered" {
			t.Fatalf("status = %q, error = %v", result.Status, result.ErrorCode)
		}
		if result.ErrorCode != nil {
			t.Fatalf("expected nil error_code, got %q", *result.ErrorCode)
		}
		if result.DurationMs < 0 {
			t.Fatalf("expected non-negative duration_ms, got %d", result.DurationMs)
		}
		if gotAuth != "Bearer tok-123" {
			t.Errorf("Authorization = %q", gotAuth)
		}
		if gotSig == "" {
			t.Errorf("expected X-OLP-Signature header")
		}
		if gotEventID == "" {
			t.Errorf("expected X-OLP-Event-ID header")
		}
		var payload map[string]any
		if err := json.Unmarshal(gotBody, &payload); err != nil {
			t.Fatalf("body is not JSON: %v", err)
		}
		if payload["test"] != true {
			t.Errorf("expected payload.test=true, got %v", payload["test"])
		}
		rawResult, _ := json.Marshal(result)
		for _, forbidden := range []string{"tok-123", "super-secret-signing-key-1234", "upstream secret body"} {
			if strings.Contains(string(rawResult), forbidden) {
				t.Errorf("test result leaked %q: %s", forbidden, rawResult)
			}
		}
	})

	t.Run("otlp_logs delivered and rejected", func(t *testing.T) {
		var reject bool
		var gotHeader string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHeader = r.Header.Get("DD-API-KEY")
			body, _ := io.ReadAll(r.Body)
			var req collogspb.ExportLogsServiceRequest
			if err := proto.Unmarshal(body, &req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			resp := &collogspb.ExportLogsServiceResponse{}
			if reject {
				resp.PartialSuccess = &collogspb.ExportLogsPartialSuccess{RejectedLogRecords: 1}
			}
			encoded, _ := proto.Marshal(resp)
			w.Header().Set("Content-Type", "application/x-protobuf")
			_, _ = w.Write(encoded)
		}))
		defer server.Close()

		sender := destination.NewSender(loopbackPolicy(), func(string) string { return "" }, "inst-1")
		spec, err := destination.ParseSpec(contract.CreateExportSinkRequestTypeOtlpLogs, contract.CreateExportSinkRequestFormatOtlp, nil)
		if err != nil {
			t.Fatal(err)
		}
		sink := stored{
			ID:          "00000000-0000-4000-8000-000000000002",
			Type:        contract.CreateExportSinkRequestTypeOtlpLogs,
			Format:      contract.CreateExportSinkRequestFormatOtlp,
			Destination: server.URL,
			Streams:     []destination.Stream{contract.CreateExportSinkRequestStreamsRequests},
		}
		cred := []byte(`{"headers":{"DD-API-KEY":"dd-secret-key"}}`)

		okResult := deliverTest(t.Context(), sender, sink, spec, cred, time.Now().UTC())
		if okResult.Status != "delivered" {
			t.Fatalf("expected delivered, got %+v", okResult)
		}
		if gotHeader != "dd-secret-key" {
			t.Errorf("DD-API-KEY = %q", gotHeader)
		}

		reject = true
		rejResult := deliverTest(t.Context(), sender, sink, spec, cred, time.Now().UTC())
		if rejResult.Status != "failed" {
			t.Fatalf("expected failed, got %+v", rejResult)
		}
		if rejResult.ErrorCode == nil || *rejResult.ErrorCode != "otlp_rejected" {
			t.Fatalf("expected otlp_rejected, got %v", rejResult.ErrorCode)
		}
	})

	t.Run("otlp_traces delivered and rejected", func(t *testing.T) {
		var reject bool
		var gotHeader string
		var gotReq *coltracepb.ExportTraceServiceRequest
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHeader = r.Header.Get("Authorization")
			body, _ := io.ReadAll(r.Body)
			var req coltracepb.ExportTraceServiceRequest
			if err := proto.Unmarshal(body, &req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gotReq = &req
			resp := &coltracepb.ExportTraceServiceResponse{}
			if reject {
				resp.PartialSuccess = &coltracepb.ExportTracePartialSuccess{RejectedSpans: 1}
			}
			encoded, _ := proto.Marshal(resp)
			w.Header().Set("Content-Type", "application/x-protobuf")
			_, _ = w.Write(encoded)
		}))
		defer server.Close()

		sender := destination.NewSender(loopbackPolicy(), func(string) string { return "" }, "inst-1")
		spec, err := destination.ParseSpec(contract.CreateExportSinkRequestTypeOtlpTraces, contract.CreateExportSinkRequestFormatOtlp, nil)
		if err != nil {
			t.Fatal(err)
		}
		sink := stored{
			ID:          "00000000-0000-4000-8000-000000000007",
			Type:        contract.CreateExportSinkRequestTypeOtlpTraces,
			Format:      contract.CreateExportSinkRequestFormatOtlp,
			Destination: server.URL + "/v1/traces",
			Streams:     []destination.Stream{contract.CreateExportSinkRequestStreamsRequests, contract.CreateExportSinkRequestStreamsTraceSpans},
		}
		cred := []byte(`{"headers":{"Authorization":"Basic dGVzdDpzZWNyZXQ="}}`)

		okResult := deliverTest(t.Context(), sender, sink, spec, cred, time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
		if okResult.Status != "delivered" {
			t.Fatalf("expected delivered, got %+v", okResult)
		}
		if gotHeader != "Basic dGVzdDpzZWNyZXQ=" {
			t.Errorf("Authorization = %q", gotHeader)
		}
		if gotReq == nil || len(gotReq.ResourceSpans) != 1 || len(gotReq.ResourceSpans[0].ScopeSpans) != 1 || len(gotReq.ResourceSpans[0].ScopeSpans[0].Spans) != 1 {
			t.Fatalf("expected one OTLP trace span, got %+v", gotReq)
		}
		span := gotReq.ResourceSpans[0].ScopeSpans[0].Spans[0]
		if len(span.TraceId) != 16 {
			t.Errorf("expected 16-byte trace_id, got %d", len(span.TraceId))
		}
		if len(span.SpanId) != 8 {
			t.Errorf("expected 8-byte span_id, got %d", len(span.SpanId))
		}
		if span.Name != "olp.export_sink.test" {
			t.Errorf("span.Name = %q", span.Name)
		}

		reject = true
		rejResult := deliverTest(t.Context(), sender, sink, spec, cred, time.Now().UTC())
		if rejResult.Status != "failed" {
			t.Fatalf("expected failed, got %+v", rejResult)
		}
		if rejResult.ErrorCode == nil || *rejResult.ErrorCode != "otlp_rejected" {
			t.Fatalf("expected otlp_rejected, got %v", rejResult.ErrorCode)
		}
	})
}

func TestDeliverTestErrorCodes(t *testing.T) {
	spec, err := destination.ParseSpec(contract.CreateExportSinkRequestTypeHttps, contract.CreateExportSinkRequestFormatJson, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("egress policy refusal returns endpoint", func(t *testing.T) {
		sender := destination.NewSender(&egress.Policy{Strict: true}, func(string) string { return "" }, "inst-1")
		sink := stored{
			ID:          "00000000-0000-4000-8000-000000000003",
			Type:        contract.CreateExportSinkRequestTypeHttps,
			Format:      contract.CreateExportSinkRequestFormatJson,
			Destination: "http://127.0.0.1:8080/hook",
			Streams:     []destination.Stream{contract.CreateExportSinkRequestStreamsRequests},
		}
		result := deliverTest(t.Context(), sender, sink, spec, nil, time.Now().UTC())
		if result.Status != "failed" || result.ErrorCode == nil || *result.ErrorCode != "endpoint" {
			t.Fatalf("expected endpoint error, got %+v", result)
		}
	})

	t.Run("upstream 500 returns status", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()
		sender := destination.NewSender(loopbackPolicy(), func(string) string { return "" }, "inst-1")
		sink := stored{
			ID:          "00000000-0000-4000-8000-000000000004",
			Type:        contract.CreateExportSinkRequestTypeHttps,
			Format:      contract.CreateExportSinkRequestFormatJson,
			Destination: server.URL,
			Streams:     []destination.Stream{contract.CreateExportSinkRequestStreamsRequests},
		}
		result := deliverTest(t.Context(), sender, sink, spec, nil, time.Now().UTC())
		if result.Status != "failed" || result.ErrorCode == nil || *result.ErrorCode != "status" {
			t.Fatalf("expected status error, got %+v", result)
		}
	})

	t.Run("deadline exceeded returns timeout", func(t *testing.T) {
		block := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-block
			w.WriteHeader(http.StatusOK)
		}))
		defer func() {
			close(block)
			server.Close()
		}()
		sender := destination.NewSender(loopbackPolicy(), func(string) string { return "" }, "inst-1")
		sink := stored{
			ID:          "00000000-0000-4000-8000-000000000005",
			Type:        contract.CreateExportSinkRequestTypeHttps,
			Format:      contract.CreateExportSinkRequestFormatJson,
			Destination: server.URL,
			Streams:     []destination.Stream{contract.CreateExportSinkRequestStreamsRequests},
		}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		result := deliverTest(ctx, sender, sink, spec, nil, time.Now().UTC())
		if result.Status != "failed" || result.ErrorCode == nil || *result.ErrorCode != "timeout" {
			t.Fatalf("expected timeout error, got %+v", result)
		}
	})

	t.Run("invalid credential returns credential", func(t *testing.T) {
		sender := destination.NewSender(loopbackPolicy(), func(string) string { return "" }, "inst-1")
		sink := stored{
			ID:          "00000000-0000-4000-8000-000000000006",
			Type:        contract.CreateExportSinkRequestTypeHttps,
			Format:      contract.CreateExportSinkRequestFormatJson,
			Destination: "https://example.invalid/hook",
			Streams:     []destination.Stream{contract.CreateExportSinkRequestStreamsRequests},
		}
		result := deliverTest(t.Context(), sender, sink, spec, []byte(`{"signing_secret":"short"}`), time.Now().UTC())
		if result.Status != "failed" || result.ErrorCode == nil || *result.ErrorCode != "credential" {
			t.Fatalf("expected credential error, got %+v", result)
		}
	})
}
