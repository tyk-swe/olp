package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func TestContextualLogUsesActiveSpanAndRequestIdentity(t *testing.T) {
	for _, endpoint := range []string{"", "http://127.0.0.1:4318/v1/traces"} {
		t.Run(endpoint, func(t *testing.T) {
			h, err := Install(Config{Endpoint: endpoint, SampleRatio: 0}, func(string) (string, bool) { return "", false })
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := h.Shutdown(t.Context()); err != nil {
					t.Error(err)
				}
			}()
			var output bytes.Buffer
			logger := slog.New(LogHandler(slog.NewJSONHandler(&output, nil))).With("component", "gateway")
			var span trace.SpanContext
			var requestID string
			h.Middleware("installation")(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				span = trace.SpanContextFromContext(r.Context())
				requestID = RequestID(r.Context())
				logger.InfoContext(r.Context(), "received")
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/models", nil))
			var line map[string]string
			if err := json.Unmarshal(output.Bytes(), &line); err != nil {
				t.Fatal(err)
			}
			if requestID == "" || line["request_id"] != requestID || line["component"] != "gateway" {
				t.Fatalf("missing request context: %v", line)
			}
			if endpoint != "" {
				if !span.IsValid() || span.IsSampled() || line["trace_id"] != span.TraceID().String() || line["span_id"] != span.SpanID().String() {
					t.Fatalf("lost unsampled trace: %v", line)
				}
			} else if line["trace_id"] != "" || line["span_id"] != "" {
				t.Fatalf("untraced log: %v", line)
			}
			output.Reset()
			logger.InfoContext(context.Background(), "background")
			if bytes.Contains(output.Bytes(), []byte("request_id")) {
				t.Fatalf("background record retained request context: %s", output.Bytes())
			}
		})
	}
}
