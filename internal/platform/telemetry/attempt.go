package telemetry

import (
	"context"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

const outcomeSuccess = "success"

type AttemptTrace struct {
	span              trace.Span
	ctx               context.Context
	propagateUpstream bool
	done              bool
}

func (t *RequestTrace) Attempt(ctx context.Context, providerKind, providerRevision, model string) (context.Context, *AttemptTrace) {
	attrs := []attribute.KeyValue{
		gatewayObserved,
		attribute.String("olp.provider_kind", providerKind),
		attribute.String("olp.provider_revision", providerRevision),
		attribute.String("olp.model", model),
	}
	if providerKind != "" {
		attrs = append(attrs, genAIProvider(providerKind))
	}
	if t == nil {
		actx, span := tracerFrom(noop.NewTracerProvider()).Start(ctx, "attempt")
		return actx, &AttemptTrace{span: span, ctx: actx}
	}
	attrs = append(attrs, t.genAIRequestAttributes()...)
	actx, span := tracerFrom(t.span.TracerProvider()).Start(trace.ContextWithSpan(ctx, t.span), "attempt",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
	return actx, &AttemptTrace{span: span, ctx: actx, propagateUpstream: t.propagateUpstream}
}

func (a *AttemptTrace) SpanContext() trace.SpanContext { return a.span.SpanContext() }

func (a *AttemptTrace) InjectUpstream(header http.Header) {
	if !a.propagateUpstream {
		return
	}
	propagation.TraceContext{}.Inject(a.ctx, propagation.HeaderCarrier(header))
}

func (a *AttemptTrace) RecordUsage(u Usage) {
	attrs := usageAttributes(u)
	if u.InputTokens != nil {
		attrs = append(attrs, attribute.Int64("olp.usage.input_tokens", *u.InputTokens))
	}
	if u.OutputTokens != nil {
		attrs = append(attrs, attribute.Int64("olp.usage.output_tokens", *u.OutputTokens))
	}
	if u.CacheReadTokens != nil {
		attrs = append(attrs, attribute.Int64("olp.usage.cached_input_tokens", *u.CacheReadTokens))
	}
	if u.MediaUnits != nil {
		attrs = append(attrs, attribute.String("olp.usage.media_units", *u.MediaUnits))
	}
	a.span.SetAttributes(attrs...)
}

func (a *AttemptTrace) RecordResponse(model string, finishReasons []string, firstOutput *time.Duration) {
	a.span.SetAttributes(responseAttributes(model, finishReasons, firstOutput)...)
}

func (a *AttemptTrace) Finish(outcome string, upstreamStatus int) {
	if a.done {
		return
	}
	a.done = true
	a.span.SetAttributes(attribute.String("olp.outcome_class", outcome))
	if upstreamStatus > 0 {
		a.span.SetAttributes(attribute.String("olp.upstream_status_class", statusClass(upstreamStatus)))
	}
	if outcome == outcomeSuccess {
		a.span.SetStatus(codes.Ok, "")
	} else {
		a.span.SetStatus(codes.Error, outcome)
	}
	a.span.End()
}

func statusClass(code int) string {
	if code < 100 || code >= 600 {
		return "invalid"
	}
	return [...]string{"1xx", "2xx", "3xx", "4xx", "5xx"}[code/100-1]
}
