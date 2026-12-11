package telemetry

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const maxHeldTraceSpans = 64

type Retention struct {
	KeepErrors bool
	SlowerThan time.Duration
}

func (r Retention) keep(root sdktrace.ReadOnlySpan) bool {
	if r.SlowerThan > 0 && root.EndTime().Sub(root.StartTime()) > r.SlowerThan {
		return true
	}
	if r.KeepErrors {
		for _, attr := range root.Attributes() {
			if attr.Key == attrErrorClass && attr.Value.AsString() != "" || attr.Key == attrStatus && attr.Value.AsInt64() >= 400 {
				return true
			}
		}
	}
	return false
}

type retentionSampler struct{ head sdktrace.Sampler }

func (s retentionSampler) Description() string {
	return "OutcomeRetention(" + s.head.Description() + ")"
}

func (s retentionSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	result := s.head.ShouldSample(p)
	if result.Decision != sdktrace.Drop {
		return result
	}
	parent := trace.SpanFromContext(p.ParentContext)
	localRoot := !parent.SpanContext().IsValid() && p.Name == "request"
	recordingParent := parent.IsRecording() && !parent.SpanContext().IsRemote()
	if localRoot || recordingParent {
		result.Decision = sdktrace.RecordOnly
	}
	return result
}

type retainingProcessor struct {
	*boundedSpanProcessor
	policy     Retention
	traceLimit prometheus.Counter

	mu                    sync.Mutex
	held                  map[trace.TraceID][]sdktrace.ReadOnlySpan
	heldTraces, heldSpans atomic.Int64
	retained, discarded   prometheus.Counter
}

func newRetainingProcessor(queue *boundedSpanProcessor, policy Retention, traceLimit prometheus.Counter) *retainingProcessor {
	return &retainingProcessor{boundedSpanProcessor: queue, policy: policy, traceLimit: traceLimit, held: make(map[trace.TraceID][]sdktrace.ReadOnlySpan)}
}

func (p *retainingProcessor) retentionFull() bool {
	return p.heldSpans.Load() >= exportQueueCapacity
}

func (p *retainingProcessor) OnStart(_ context.Context, span sdktrace.ReadWriteSpan) {
	if span.SpanContext().IsSampled() || span.Parent().IsValid() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.retentionFull() {
		p.held[span.SpanContext().TraceID()] = nil
		p.heldTraces.Add(1)
		p.heldSpans.Add(1)
	}
}

func (p *retainingProcessor) OnEnd(span sdktrace.ReadOnlySpan) {
	if span.SpanContext().IsSampled() {
		p.enqueue(span)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	id := span.SpanContext().TraceID()
	children, ok := p.held[id]
	if !ok {
		p.dropped.Inc()
		return
	}
	if !span.Parent().IsValid() {
		delete(p.held, id)
		p.heldTraces.Add(-1)
		p.heldSpans.Add(-int64(len(children) + 1))
		if !p.policy.keep(span) {
			if p.discarded != nil {
				p.discarded.Inc()
			}
			return
		}
		if p.retained != nil {
			p.retained.Inc()
		}
		p.enqueue(span)
		for _, child := range children {
			p.enqueue(child)
		}
		return
	}
	if len(children)+1 >= maxHeldTraceSpans {
		p.traceLimit.Inc()
		return
	}
	if p.retentionFull() {
		p.dropped.Inc()
		return
	}
	p.held[id] = append(children, span)
	p.heldSpans.Add(1)
}
