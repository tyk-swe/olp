package telemetry

import (
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
)

func TestNonRecordingRequestsSkipStageSpans(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	sampler := sdktrace.ParentBased(sdktrace.NeverSample(), sdktrace.WithLocalParentNotSampled(sdktrace.AlwaysSample()))
	provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler), sdktrace.WithSyncer(exporter))
	ctx, root := provider.Tracer("unsampled").Start(t.Context(), "request")
	defer root.End()
	allocs := testing.AllocsPerRun(20, func() {
		AdmissionQueue.Start(ctx).EndQueue("normal", true, false)
		CacheLookup.Start(ctx).EndLookup("miss", "")
		Guardrail.Start(ctx).EndGuardrail(guardrailpolicy.Evidence{}, 1)
		ExecuteTool.Start(ctx).EndTool("set", "search")
	})
	if allocs != 0 || len(exporter.GetSpans()) != 0 {
		t.Errorf("nonrecording request stages used %f allocations and exported %d spans", allocs, len(exporter.GetSpans()))
	}
}
