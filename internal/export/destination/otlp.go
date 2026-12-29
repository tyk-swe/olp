package destination

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/tyk-swe/olp/internal/access/contract"
)

type otlpLogsSpec struct{}

func parseOTLPLogs(_ Type, settings json.RawMessage) (Spec, error) {
	return otlpLogsSpec{}, decodeSettings(contract.CreateExportSinkRequestFormatOtlp, settings, &struct{}{})
}

type otlpLogs struct{ headers map[string]string }

func (otlpLogsSpec) transport(raw []byte, strict bool) (transport, error) {
	var credential struct {
		Headers map[string]string `json:"headers"`
	}
	if err := decodeCredential(raw, strict, &credential, "otlp_logs credentials carry only headers"); err != nil {
		return nil, err
	}
	return otlpLogs{headers: credential.Headers}, checkHeaders(credential.Headers)
}

type otlpTracesSpec struct{}

func parseOTLPTraces(_ Type, settings json.RawMessage) (Spec, error) {
	return otlpTracesSpec{}, decodeSettings(contract.CreateExportSinkRequestFormatOtlp, settings, &struct{}{})
}

type otlpTraces struct{ headers map[string]string }

func (otlpTracesSpec) transport(raw []byte, strict bool) (transport, error) {
	var credential struct {
		Headers map[string]string `json:"headers"`
	}
	if err := decodeCredential(raw, strict, &credential, "otlp_traces credentials carry only headers"); err != nil {
		return nil, err
	}
	return otlpTraces{headers: credential.Headers}, checkHeaders(credential.Headers)
}

func text(value string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: value}}
}

func intValue(value int64) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: value}}
}

func doubleValue(value float64) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: value}}
}

func boolValue(value bool) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: value}}
}

func otlpResourceAttributes(installation string) []*commonpb.KeyValue {
	attributes := []*commonpb.KeyValue{{Key: "service.name", Value: text("openllmproxy")}}
	if installation != "" {
		attributes = append(attributes, &commonpb.KeyValue{Key: "olp.installation_id", Value: text(installation)})
	}
	return attributes
}

func (o otlpLogs) send(ctx context.Context, s *Sender, _ Target, endpoint *url.URL, record Record) error {
	payload, err := proto.Marshal(&collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: otlpResourceAttributes(s.installation)},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			TimeUnixNano: uint64(record.At.UnixNano()),
			Body:         text(string(record.Data)),
			Attributes: []*commonpb.KeyValue{
				{Key: "olp.event_id", Value: text(record.ID)},
				{Key: "olp.stream", Value: text(record.Stream)},
			},
		}}}},
	}}})
	if err != nil {
		return sendError("endpoint", err)
	}
	request, err := post(ctx, endpoint, "application/x-protobuf", payload)
	if err != nil {
		return err
	}
	for name, value := range o.headers {
		request.Header.Set(name, value)
	}
	response, err := s.response(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDeliveryResponseBytes+1))
	if err != nil || len(body) > maxDeliveryResponseBytes {
		return sendError("otlp_response", nil)
	}
	var result collogspb.ExportLogsServiceResponse
	if proto.Unmarshal(body, &result) != nil {
		return sendError("otlp_response", nil)
	}
	if result.GetPartialSuccess().GetRejectedLogRecords() > 0 {
		return &SendError{Code: "otlp_rejected", Rejected: true}
	}
	return nil
}

func (o otlpTraces) send(ctx context.Context, s *Sender, _ Target, endpoint *url.URL, record Record) error {
	traceReq, err := buildTraceRequest(s.installation, record)
	if err != nil {
		return sendError("endpoint", err)
	}
	payload, err := proto.Marshal(traceReq)
	if err != nil {
		return sendError("endpoint", err)
	}
	request, err := post(ctx, endpoint, "application/x-protobuf", payload)
	if err != nil {
		return err
	}
	for name, value := range o.headers {
		request.Header.Set(name, value)
	}
	response, err := s.response(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDeliveryResponseBytes+1))
	if err != nil || len(body) > maxDeliveryResponseBytes {
		return sendError("otlp_response", nil)
	}
	var result coltracepb.ExportTraceServiceResponse
	if proto.Unmarshal(body, &result) != nil {
		return sendError("otlp_response", nil)
	}
	if result.GetPartialSuccess().GetRejectedSpans() > 0 {
		return &SendError{Code: "otlp_rejected", Rejected: true}
	}
	return nil
}

func buildTraceRequest(installation string, record Record) (*coltracepb.ExportTraceServiceRequest, error) {
	span, err := buildTraceSpan(installation, record)
	if err != nil {
		return nil, err
	}
	return &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: otlpResourceAttributes(installation)},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Scope: &commonpb.InstrumentationScope{Name: "openllmproxy"},
				Spans: []*tracepb.Span{span},
			}},
		}},
	}, nil
}

type traceEnvelope struct {
	EventID    string          `json:"event_id"`
	Stream     string          `json:"stream"`
	SourceID   string          `json:"source_id"`
	ProjectID  string          `json:"project_id"`
	Route      string          `json:"route"`
	Outcome    string          `json:"outcome"`
	OccurredAt string          `json:"occurred_at"`
	Test       bool            `json:"test"`
	Event      string          `json:"event"`
	Data       json.RawMessage `json:"data"`
}

func buildTraceSpan(installation string, record Record) (*tracepb.Span, error) {
	var env traceEnvelope
	if err := json.Unmarshal(record.Data, &env); err != nil {
		return nil, fmt.Errorf("decode trace envelope: %w", err)
	}
	rawData := env.Data
	if len(rawData) == 0 || string(rawData) == "null" {
		rawData = record.Data
	}
	streamName := cmp.Or(record.Stream, env.Stream)
	eventID := cmp.Or(record.ID, env.EventID)

	if env.Test {
		return buildTestTraceSpan(installation, eventID, streamName, env, record.At, rawData)
	}
	switch streamName {
	case string(TraceSpansStream):
		return buildClientTraceSpan(installation, eventID, streamName, env, record.At, rawData)
	case string(RequestsStream):
		return buildRequestTraceSpan(installation, eventID, streamName, env, record.At, rawData)
	case string(AttemptsStream):
		return buildAttemptTraceSpan(installation, eventID, streamName, env, record.At, rawData)
	case string(GuardrailDecisionsStream):
		return buildGuardrailTraceSpan(installation, eventID, streamName, env, record.At, rawData)
	default:
		return buildTestTraceSpan(installation, eventID, streamName, env, record.At, rawData)
	}
}

type clientSpanStatusValue struct {
	code tracepb.Status_StatusCode
}

func (s *clientSpanStatusValue) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		s.code = tracepb.Status_STATUS_CODE_UNSET
		return nil
	}
	if trimmed[0] == '"' {
		var raw string
		if err := json.Unmarshal(trimmed, &raw); err != nil {
			return err
		}
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "ok", "1", "status_code_ok":
			s.code = tracepb.Status_STATUS_CODE_OK
		case "error", "2", "status_code_error":
			s.code = tracepb.Status_STATUS_CODE_ERROR
		default:
			s.code = tracepb.Status_STATUS_CODE_UNSET
		}
		return nil
	}
	var numeric int32
	if err := json.Unmarshal(trimmed, &numeric); err != nil {
		return fmt.Errorf("invalid client span status %s: %w", string(trimmed), err)
	}
	switch tracepb.Status_StatusCode(numeric) {
	case tracepb.Status_STATUS_CODE_OK:
		s.code = tracepb.Status_STATUS_CODE_OK
	case tracepb.Status_STATUS_CODE_ERROR:
		s.code = tracepb.Status_STATUS_CODE_ERROR
	default:
		s.code = tracepb.Status_STATUS_CODE_UNSET
	}
	return nil
}

type clientTraceSpanPayload struct {
	ID             string                `json:"id"`
	ProjectID      string                `json:"project_id"`
	TraceID        string                `json:"trace_id"`
	SpanID         string                `json:"span_id"`
	ParentSpanID   string                `json:"parent_span_id"`
	RunID          string                `json:"run_id"`
	AttemptID      string                `json:"attempt_id"`
	StartedNanos   int64                 `json:"started_nanos"`
	EndedNanos     int64                 `json:"ended_nanos"`
	Category       string                `json:"category"`
	Status         clientSpanStatusValue `json:"status"`
	Attributes     map[string]any        `json:"attributes"`
	EvidenceOrigin string                `json:"evidence_origin"`
}

func buildTestTraceSpan(installation, eventID, streamName string, env traceEnvelope, at time.Time, rawData json.RawMessage) (*tracepb.Span, error) {
	var p clientTraceSpanPayload
	if err := json.Unmarshal(rawData, &p); err != nil {
		return nil, fmt.Errorf("decode test trace span payload: %w", err)
	}
	seed := cmp.Or(eventID, env.SourceID, "olp.export_sink.test")
	traceID := parseHexID(p.TraceID, 16)
	if traceID == nil {
		traceID = deterministicTraceID("test", seed)
	}
	spanID := parseHexID(p.SpanID, 8)
	if spanID == nil {
		spanID = deterministicSpanID("test", seed)
	}
	startNano, endNano := nanosRange(p.StartedNanos, p.EndedNanos, at)
	attrs := baseOLPAttributes(installation, eventID, streamName, env.Route)
	attrs = append(attrs, &commonpb.KeyValue{Key: "olp.test", Value: boolValue(true)})
	attrs = appendMapAttributes(attrs, p.Attributes)
	return &tracepb.Span{
		TraceId:           traceID,
		SpanId:            spanID,
		Name:              cmp.Or(p.Category, env.Event, "olp.export_sink.test"),
		Kind:              tracepb.Span_SPAN_KIND_INTERNAL,
		StartTimeUnixNano: startNano,
		EndTimeUnixNano:   endNano,
		Attributes:        attrs,
		Status:            &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK},
	}, nil
}

func buildClientTraceSpan(installation, eventID, streamName string, env traceEnvelope, at time.Time, rawData json.RawMessage) (*tracepb.Span, error) {
	var p clientTraceSpanPayload
	if err := json.Unmarshal(rawData, &p); err != nil {
		return nil, fmt.Errorf("decode client trace span payload: %w", err)
	}
	seed := cmp.Or(p.ID, env.SourceID, eventID)
	traceID := parseHexID(p.TraceID, 16)
	if traceID == nil {
		traceID = deterministicTraceID("trace_span", seed)
	}
	spanID := parseHexID(p.SpanID, 8)
	if spanID == nil {
		spanID = deterministicSpanID("trace_span", seed)
	}
	parentSpanID := parseHexID(p.ParentSpanID, 8)
	if parentSpanID == nil && p.AttemptID != "" {
		parentSpanID = deterministicSpanID("attempt", p.AttemptID)
	}
	startNano, endNano := nanosRange(p.StartedNanos, p.EndedNanos, at)
	attrs := baseOLPAttributes(installation, eventID, streamName, env.Route)
	if p.Category != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.span.category", Value: text(p.Category)})
	}
	if p.EvidenceOrigin != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.evidence_origin", Value: text(p.EvidenceOrigin)})
	}
	if p.RunID != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.run_id", Value: text(p.RunID)})
	}
	if p.AttemptID != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.attempt_id", Value: text(p.AttemptID)})
	}
	attrs = appendMapAttributes(attrs, p.Attributes)
	return &tracepb.Span{
		TraceId:           traceID,
		SpanId:            spanID,
		ParentSpanId:      parentSpanID,
		Name:              cmp.Or(p.Category, "trace_span"),
		Kind:              tracepb.Span_SPAN_KIND_INTERNAL,
		StartTimeUnixNano: startNano,
		EndTimeUnixNano:   endNano,
		Attributes:        attrs,
		Status:            clientSpanStatus(p.Status),
	}, nil
}

type requestSpanPayload struct {
	ID             string `json:"id"`
	RequestID      string `json:"request_id"`
	TraceID        string `json:"trace_id"`
	RouteSlug      string `json:"route_slug"`
	Route          string `json:"route"`
	Operation      string `json:"operation"`
	Surface        string `json:"surface"`
	ProviderKind   string `json:"provider_kind"`
	ProviderName   string `json:"provider_name"`
	Provider       string `json:"provider"`
	RequestModel   string `json:"request_model"`
	ResponseModel  string `json:"response_model"`
	UpstreamModel  string `json:"upstream_model"`
	Model          string `json:"model"`
	StartedAt      string `json:"started_at"`
	CompletedAt    string `json:"completed_at"`
	StatusCode     *int   `json:"status_code"`
	ErrorClass     string `json:"error_class"`
	TotalLatencyMs *int64 `json:"total_latency_ms"`
	LatencyMs      *int64 `json:"latency_ms"`
	AttemptCount   *int64 `json:"attempt_count"`
	InputTokens    *int64 `json:"input_tokens"`
	OutputTokens   *int64 `json:"output_tokens"`
	Origin         string `json:"origin"`
}

func buildRequestTraceSpan(installation, eventID, streamName string, env traceEnvelope, at time.Time, rawData json.RawMessage) (*tracepb.Span, error) {
	var p requestSpanPayload
	if err := json.Unmarshal(rawData, &p); err != nil {
		return nil, fmt.Errorf("decode request trace span payload: %w", err)
	}
	requestID := cmp.Or(p.ID, p.RequestID, env.SourceID, eventID)
	traceID := parseHexID(p.TraceID, 16)
	if traceID == nil {
		traceID = deterministicTraceID("request", requestID)
	}
	spanID := deterministicSpanID("request", requestID)
	routeSlug := cmp.Or(p.RouteSlug, p.Route, env.Route)
	startNano, endNano := timeRange(p.StartedAt, p.CompletedAt, cmp.Or(p.TotalLatencyMs, p.LatencyMs), at)
	operation := canonicalGenAIOperation(p.Operation)
	provider := resolveGenAIProvider(p.ProviderKind, p.ProviderName, p.Provider, nil)

	attrs := baseOLPAttributes(installation, eventID, streamName, routeSlug)
	if requestID != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.request_id", Value: text(requestID)})
	}
	attrs = appendGenAIAttributes(attrs, genAIAttributes{
		operation:     operation,
		provider:      provider,
		requestModel:  cmp.Or(p.RequestModel, p.Model, p.UpstreamModel, routeSlug),
		responseModel: cmp.Or(p.ResponseModel, p.UpstreamModel),
		inputTokens:   p.InputTokens,
		outputTokens:  p.OutputTokens,
	})
	if p.Surface != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.surface", Value: text(p.Surface)})
	}
	if p.Origin != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.origin", Value: text(p.Origin)})
	}
	if p.AttemptCount != nil {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.attempt_count", Value: intValue(*p.AttemptCount)})
	}
	if p.StatusCode != nil {
		attrs = append(attrs, &commonpb.KeyValue{Key: "http.response.status_code", Value: intValue(int64(*p.StatusCode))})
	}
	if p.ErrorClass != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "error.type", Value: text(p.ErrorClass)})
	}

	name := spanName(operation, routeSlug, "olp.request")
	return &tracepb.Span{
		TraceId:           traceID,
		SpanId:            spanID,
		Name:              name,
		Kind:              tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: startNano,
		EndTimeUnixNano:   endNano,
		Attributes:        attrs,
		Status:            httpSpanStatus(p.StatusCode, p.ErrorClass, env.Outcome),
	}, nil
}

type attemptSpanPayload struct {
	ID                string         `json:"id"`
	AttemptID         string         `json:"attempt_id"`
	RequestID         string         `json:"request_id"`
	TraceID           string         `json:"trace_id"`
	Ordinal           *int64         `json:"ordinal"`
	ProviderKind      string         `json:"provider_kind"`
	ProviderName      string         `json:"provider_name"`
	Provider          string         `json:"provider"`
	UpstreamModel     string         `json:"upstream_model"`
	RequestModel      string         `json:"request_model"`
	ResponseModel     string         `json:"response_model"`
	Operation         string         `json:"operation"`
	StartedAt         string         `json:"started_at"`
	CompletedAt       string         `json:"completed_at"`
	StatusCode        *int           `json:"status_code"`
	ErrorClass        string         `json:"error_class"`
	LatencyMs         *int64         `json:"latency_ms"`
	InputTokens       *int64         `json:"input_tokens"`
	OutputTokens      *int64         `json:"output_tokens"`
	ProviderRequestID string         `json:"provider_request_id"`
	Routing           map[string]any `json:"routing"`
}

func buildAttemptTraceSpan(installation, eventID, streamName string, env traceEnvelope, at time.Time, rawData json.RawMessage) (*tracepb.Span, error) {
	var p attemptSpanPayload
	if err := json.Unmarshal(rawData, &p); err != nil {
		return nil, fmt.Errorf("decode attempt trace span payload: %w", err)
	}
	attemptID := cmp.Or(p.ID, p.AttemptID, env.SourceID, eventID)
	requestID := p.RequestID
	traceID := parseHexID(p.TraceID, 16)
	if traceID == nil {
		traceID = deterministicTraceID("request", cmp.Or(requestID, attemptID))
	}
	spanID := deterministicSpanID("attempt", attemptID)
	var parentSpanID []byte
	if requestID != "" {
		parentSpanID = deterministicSpanID("request", requestID)
	}
	startNano, endNano := timeRange(p.StartedAt, p.CompletedAt, p.LatencyMs, at)

	provider := resolveGenAIProvider(p.ProviderKind, p.ProviderName, p.Provider, p.Routing)
	operation := canonicalGenAIOperation(cmp.Or(p.Operation, routingString(p.Routing, "operation")))
	attrs := baseOLPAttributes(installation, eventID, streamName, env.Route)
	if requestID != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.request_id", Value: text(requestID)})
	}
	if attemptID != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.attempt_id", Value: text(attemptID)})
	}
	if p.Ordinal != nil {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.attempt.ordinal", Value: intValue(*p.Ordinal)})
	}
	if p.ProviderRequestID != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.response.id", Value: text(p.ProviderRequestID)})
	}
	attrs = appendGenAIAttributes(attrs, genAIAttributes{
		operation:     operation,
		provider:      provider,
		requestModel:  cmp.Or(p.RequestModel, p.UpstreamModel),
		responseModel: cmp.Or(p.ResponseModel, p.UpstreamModel),
		inputTokens:   p.InputTokens,
		outputTokens:  p.OutputTokens,
	})
	if p.StatusCode != nil {
		attrs = append(attrs, &commonpb.KeyValue{Key: "http.response.status_code", Value: intValue(int64(*p.StatusCode))})
	}
	if p.ErrorClass != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "error.type", Value: text(p.ErrorClass)})
	}

	name := spanName(operation, cmp.Or(p.UpstreamModel, p.RequestModel), "olp.attempt")
	return &tracepb.Span{
		TraceId:           traceID,
		SpanId:            spanID,
		ParentSpanId:      parentSpanID,
		Name:              name,
		Kind:              tracepb.Span_SPAN_KIND_CLIENT,
		StartTimeUnixNano: startNano,
		EndTimeUnixNano:   endNano,
		Attributes:        attrs,
		Status:            httpSpanStatus(p.StatusCode, p.ErrorClass, env.Outcome),
	}, nil
}

type guardrailSpanPayload struct {
	RequestID string           `json:"request_id"`
	TraceID   string           `json:"trace_id"`
	Decisions []map[string]any `json:"decisions"`
}

func buildGuardrailTraceSpan(installation, eventID, streamName string, env traceEnvelope, at time.Time, rawData json.RawMessage) (*tracepb.Span, error) {
	var p guardrailSpanPayload
	if err := json.Unmarshal(rawData, &p); err != nil {
		return nil, fmt.Errorf("decode guardrail trace span payload: %w", err)
	}
	requestID := cmp.Or(p.RequestID, env.SourceID)
	traceID := parseHexID(p.TraceID, 16)
	if traceID == nil {
		traceID = deterministicTraceID("request", cmp.Or(requestID, eventID))
	}
	spanID := deterministicSpanID("guardrail", cmp.Or(requestID, eventID))
	var parentSpanID []byte
	if requestID != "" {
		parentSpanID = deterministicSpanID("request", requestID)
	}
	startNano, endNano := timeRange(env.OccurredAt, env.OccurredAt, nil, at)

	attrs := baseOLPAttributes(installation, eventID, streamName, env.Route)
	if requestID != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.request_id", Value: text(requestID)})
	}
	attrs = append(attrs, &commonpb.KeyValue{Key: "olp.guardrail.decision_count", Value: intValue(int64(len(p.Decisions)))})

	status := &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK}
	for _, d := range p.Decisions {
		action, _ := d["action"].(string)
		outcome, _ := d["outcome"].(string)
		if action == "block" || outcome == "block" || outcome == "error" || outcome == "failure" {
			status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: cmp.Or(action, outcome)}
			break
		}
	}
	if status.Code == tracepb.Status_STATUS_CODE_OK && env.Outcome == "failure" {
		status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "failure"}
	}

	return &tracepb.Span{
		TraceId:           traceID,
		SpanId:            spanID,
		ParentSpanId:      parentSpanID,
		Name:              "guardrail.evaluate",
		Kind:              tracepb.Span_SPAN_KIND_INTERNAL,
		StartTimeUnixNano: startNano,
		EndTimeUnixNano:   endNano,
		Attributes:        attrs,
		Status:            status,
	}, nil
}

type genAIAttributes struct {
	operation     string
	provider      string
	requestModel  string
	responseModel string
	inputTokens   *int64
	outputTokens  *int64
}

func appendGenAIAttributes(attrs []*commonpb.KeyValue, g genAIAttributes) []*commonpb.KeyValue {
	if g.operation != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.operation.name", Value: text(g.operation)})
	}
	if g.provider != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.provider.name", Value: text(g.provider)})
	}
	if g.requestModel != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.request.model", Value: text(g.requestModel)})
	}
	if g.responseModel != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.response.model", Value: text(g.responseModel)})
	}
	if g.inputTokens != nil {
		attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.usage.input_tokens", Value: intValue(*g.inputTokens)})
	}
	if g.outputTokens != nil {
		attrs = append(attrs, &commonpb.KeyValue{Key: "gen_ai.usage.output_tokens", Value: intValue(*g.outputTokens)})
	}
	return attrs
}

func baseOLPAttributes(installation, eventID, streamName, routeSlug string) []*commonpb.KeyValue {
	attrs := make([]*commonpb.KeyValue, 0, 4)
	if eventID != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.event_id", Value: text(eventID)})
	}
	if streamName != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.stream", Value: text(streamName)})
	}
	if routeSlug != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.route_slug", Value: text(routeSlug)})
	}
	if installation != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: "olp.installation_id", Value: text(installation)})
	}
	return attrs
}

func appendMapAttributes(attrs []*commonpb.KeyValue, values map[string]any) []*commonpb.KeyValue {
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if val := anyToOTLPValue(values[key]); val != nil {
			attrs = append(attrs, &commonpb.KeyValue{Key: key, Value: val})
		}
	}
	return attrs
}

func anyToOTLPValue(v any) *commonpb.AnyValue {
	switch typed := v.(type) {
	case nil:
		return nil
	case string:
		return text(typed)
	case bool:
		return boolValue(typed)
	case float64:
		if math.Trunc(typed) == typed && typed >= math.MinInt64 && typed <= math.MaxInt64 {
			return intValue(int64(typed))
		}
		return doubleValue(typed)
	case int64:
		return intValue(typed)
	case int:
		return intValue(int64(typed))
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return nil
		}
		return text(string(encoded))
	}
}

func parseHexID(raw string, size int) []byte {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) != size*2 {
		return nil
	}
	decoded, err := hex.DecodeString(trimmed)
	if err != nil || len(decoded) != size || isAllZero(decoded) {
		return nil
	}
	return decoded
}

func deterministicTraceID(namespace, id string) []byte {
	sum := sha256.Sum256([]byte(namespace + ":" + id))
	out := append([]byte(nil), sum[:16]...)
	if isAllZero(out) {
		out[15] = 1
	}
	return out
}

func deterministicSpanID(namespace, id string) []byte {
	sum := sha256.Sum256([]byte(namespace + ":" + id))
	out := append([]byte(nil), sum[:8]...)
	if isAllZero(out) {
		out[7] = 1
	}
	return out
}

func isAllZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func nanosRange(startedNanos, endedNanos int64, fallback time.Time) (uint64, uint64) {
	start := startedNanos
	if start <= 0 {
		start = fallback.UnixNano()
	}
	if start < 0 {
		start = 0
	}
	end := max(endedNanos, start)
	return uint64(start), uint64(end)
}

func timeRange(startedAt, completedAt string, latencyMs *int64, fallback time.Time) (uint64, uint64) {
	start, ok := parseTimestamp(startedAt)
	if !ok {
		start = fallback
	}
	end, ok := parseTimestamp(completedAt)
	if !ok {
		if latencyMs != nil && *latencyMs > 0 {
			end = start.Add(time.Duration(*latencyMs) * time.Millisecond)
		} else {
			end = start
		}
	}
	if end.Before(start) {
		end = start
	}
	return uint64(max(start.UnixNano(), 0)), uint64(max(end.UnixNano(), 0))
}

func parseTimestamp(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func clientSpanStatus(status clientSpanStatusValue) *tracepb.Status {
	return &tracepb.Status{Code: status.code}
}

func canonicalGenAIOperation(raw string) string {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	switch normalized {
	case "":
		return ""
	case "generation", "chat", "chat_completion", "chat_completions":
		return "chat"
	case "embeddings", "embedding":
		return "embeddings"
	case "text_completion", "completion", "completions":
		return "text_completion"
	default:
		return normalized
	}
}

func canonicalGenAIProvider(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if _, err := uuid.Parse(trimmed); err == nil {
		return ""
	}
	normalized := strings.ToLower(trimmed)
	switch normalized {
	case "openai":
		return "openai"
	case "anthropic":
		return "anthropic"
	case "bedrock", "aws.bedrock", "amazon-bedrock", "amazon_bedrock":
		return "aws.bedrock"
	case "vertex_ai", "gcp.vertex_ai", "google-vertex", "vertex":
		return "gcp.vertex_ai"
	case "gemini", "gcp.gemini", "google-gemini":
		return "gcp.gemini"
	case "azure_openai", "azure.ai.openai", "azure-openai":
		return "azure.ai.openai"
	case "watsonx", "ibm.watsonx.ai":
		return "ibm.watsonx.ai"
	case "sagemaker", "aws.sagemaker":
		return "aws.sagemaker"
	case "azure_ai_search", "azure.ai.search":
		return "azure.ai.search"
	default:
		return normalized
	}
}

func resolveGenAIProvider(kind, name, legacy string, routing map[string]any) string {
	normalizedKind := strings.ToLower(strings.TrimSpace(kind))
	if normalizedKind == "openai_compatible" || normalizedKind == "plugin" {
		for _, candidate := range []string{name, legacy, routingString(routing, "provider_kind", "provider", "provider_name")} {
			if canonical := canonicalGenAIProvider(candidate); canonical != "" {
				return canonical
			}
		}
		return normalizedKind
	}
	for _, candidate := range []string{
		kind,
		name,
		legacy,
		routingString(routing, "provider_kind", "provider", "provider_name"),
	} {
		if canonical := canonicalGenAIProvider(candidate); canonical != "" {
			return canonical
		}
	}
	return ""
}

func httpSpanStatus(statusCode *int, errorClass, outcome string) *tracepb.Status {
	if errorClass != "" {
		return &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: errorClass}
	}
	if statusCode != nil {
		if *statusCode >= 400 {
			return &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
		}
		if *statusCode >= 200 && *statusCode < 300 {
			return &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK}
		}
	}
	switch outcome {
	case "failure":
		return &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
	case "success":
		return &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK}
	default:
		return &tracepb.Status{Code: tracepb.Status_STATUS_CODE_UNSET}
	}
}

func spanName(operation, target, fallback string) string {
	switch {
	case operation != "" && target != "":
		return operation + " " + target
	case operation != "":
		return operation
	case target != "":
		return target
	default:
		return fallback
	}
}

func routingString(routing map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := routing[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}
