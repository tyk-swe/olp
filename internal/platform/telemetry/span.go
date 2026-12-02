package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
)

const (
	attrStatus                = attribute.Key("olp.status")
	attrFirstByteMS           = attribute.Key("olp.time_to_first_byte_ms")
	attrTotalMS               = attribute.Key("olp.total_duration_ms")
	attrErrorClass            = attribute.Key("olp.error_class")
	errorClassClientCancelled = "client_cancelled"
)

var gatewayObserved = attribute.String("olp.evidence_origin", "gateway_observed")

func tracerFrom(provider trace.TracerProvider) trace.Tracer {
	return provider.Tracer("openllmproxy", trace.WithSchemaURL(semconv.SchemaURL))
}

func errorClassAttributes(errorClass string) []attribute.KeyValue {
	if errorClass == "" {
		return nil
	}
	if errorClass == errorClassClientCancelled {
		return []attribute.KeyValue{attrErrorClass.String(errorClass), attribute.Bool("olp.cancelled", true)}
	}
	return []attribute.KeyValue{attrErrorClass.String(errorClass)}
}

func genAIOperation(operation, surface, family string) attribute.KeyValue {
	switch {
	case operation == "":
		return attribute.KeyValue{}
	case operation != "generation":
		return semconv.GenAIOperationNameKey.String(operation)
	case surface == "gemini":
		return semconv.GenAIOperationNameGenerateContent
	case family == "mistral_fim":
		return semconv.GenAIOperationNameTextCompletion
	}
	return semconv.GenAIOperationNameChat
}

func genAIProvider(kind string) attribute.KeyValue {
	switch kind {
	case "anthropic":
		return semconv.GenAIProviderNameAnthropic
	case "azure_openai":
		return semconv.GenAIProviderNameAzureAIOpenAI
	case "bedrock":
		return semconv.GenAIProviderNameAWSBedrock
	case "gemini":
		return semconv.GenAIProviderNameGCPGemini
	case "openai":
		return semconv.GenAIProviderNameOpenAI
	case "vertex_ai":
		return semconv.GenAIProviderNameGCPVertexAI
	case "watsonx":
		return semconv.GenAIProviderNameIBMWatsonxAI
	}
	return semconv.GenAIProviderNameKey.String(kind)
}

func responseAttributes(model string, inputTokens, outputTokens *int64, finishReasons []string) []attribute.KeyValue {
	attrs := []attribute.KeyValue{}
	if model != "" {
		attrs = append(attrs, semconv.GenAIResponseModelKey.String(model))
	}
	if inputTokens != nil {
		attrs = append(attrs, semconv.GenAIUsageInputTokensKey.Int64(*inputTokens))
	}
	if outputTokens != nil {
		attrs = append(attrs, semconv.GenAIUsageOutputTokensKey.Int64(*outputTokens))
	}
	if len(finishReasons) != 0 {
		attrs = append(attrs, semconv.GenAIResponseFinishReasonsKey.StringSlice(finishReasons))
	}
	return attrs
}

type stageName string

const (
	AdmissionQueue stageName = "admission.queue"
	CacheLookup    stageName = "cache.lookup"
	Guardrail      stageName = "guardrail"
	ExecuteTool    stageName = "execute_tool"
)

type stage struct{ span trace.Span }

func (name stageName) Start(ctx context.Context) stage {
	parent := trace.SpanFromContext(ctx)
	if !parent.IsRecording() {
		return stage{}
	}
	_, span := tracerFrom(parent.TracerProvider()).Start(ctx, string(name))
	return stage{span}
}

func (s stage) EndQueue(priority string, admitted bool, cancelled bool) {
	if s.span == nil {
		return
	}
	result := "timeout"
	if admitted {
		result = "admitted"
	} else if cancelled {
		result = "cancelled"
	}
	s.span.SetAttributes(attribute.String("olp.priority_class", priority), attribute.String("olp.queue_result", result))
	s.span.End()
}

func (s stage) EndLookup(result, reason string) {
	if s.span == nil {
		return
	}
	s.span.SetAttributes(attribute.String("olp.cache_result", result), attribute.String("olp.cache_lookup_reason", reason))
	s.span.End()
}

func (s stage) EndGuardrail(e guardrailpolicy.Evidence, revision int64) {
	if s.span == nil {
		return
	}
	s.span.SetAttributes(attribute.String("olp.guardrail_id", e.GuardrailID),
		attribute.String("olp.guardrail_phase", string(e.Phase)), attribute.String("olp.guardrail_action", string(e.Action)),
		attribute.String("olp.guardrail_outcome", string(e.Outcome)))
	if revision > 0 {
		s.span.SetAttributes(attribute.Int64("olp.guardrail_revision", revision))
	}
	s.span.End()
}

func (s stage) EndTool(toolset, name string) {
	if s.span == nil {
		return
	}
	s.span.SetAttributes(semconv.GenAIOperationNameExecuteTool, semconv.GenAIToolNameKey.String(name), attribute.String("olp.toolset_id", toolset))
	s.span.End()
}
