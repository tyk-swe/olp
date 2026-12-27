package guardeval

import (
	"context"
	"slices"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardstream"
	"github.com/tyk-swe/olp/internal/guardrails"
)

type Inspection struct {
	*State
	RequestID     string
	Route         string
	Family        wire.Format
	InternalModel bool
	Streaming     bool
}

type Surface struct {
	Unary         bool
	OpaqueInput   bool
	RetainsOutput bool
	Request       *wire.Request
	Window        int
}

func (g Inspection) Begin(ctx context.Context, engine *guardrails.Engine, surface Surface) *fault.Error {
	g.Engine = engine
	if g.InternalModel {
		g.Engine = g.Engine.WithoutModelGuardrails()
	}
	if g.Engine == nil {
		return nil
	}
	// Unary operation codecs expose inspection text but cannot apply rewritten
	// segments to their typed request and result documents.
	if surface.Unary {
		if err := g.Engine.ValidateRewrites(); err != nil {
			return fault.Guardrail(err)
		}
	}
	g.Context = ctx
	if g.masks == nil {
		g.masks = &guardrails.Masking{}
	}
	if surface.OpaqueInput {
		for _, phase := range []guardrail.Phase{guardrail.Input, guardrail.InputParallel} {
			result, err := g.Engine.Unavailable(phase)
			g.Record(result.Decisions)
			if err != nil {
				return fault.Guardrail(err)
			}
		}
	}
	if surface.RetainsOutput {
		if err := g.Engine.ValidateRetainedOutput(); err != nil {
			return fault.Guardrail(err)
		}
	}
	if g.Streaming {
		if err := g.checkStream(surface.Request.OIF().Document()); err != nil {
			return fault.Guardrail(err)
		}
		if err := g.Engine.ValidateStream(surface.Window); err != nil {
			return fault.Guardrail(err)
		}
	}
	return nil
}

func (g Inspection) checkStream(document oif.Document) error {
	if g.Family == wire.Completions && (g.Engine.HasAction(guardrail.Output, guardrail.Block) || g.Engine.HasAction(guardrail.Output, guardrail.Redact) || g.Engine.HasAction(guardrail.Input, guardrail.Mask)) {
		if value, ok := document.Root().Lookup("logprobs"); ok && value.Kind() != oif.Null {
			return guardrails.ErrSurface
		}
	}
	if (g.Family == wire.Chat || g.Family == wire.Completions) && g.Streaming &&
		(g.Engine.HasPhase(guardrail.OutputStream) || g.Engine.HasAction(guardrail.Input, guardrail.Mask)) {
		// Log-probability alternatives and their byte encodings are separate
		// output surfaces that cannot share the content delta's stream window.
		if value, ok := document.Root().Lookup("logprobs"); ok && (value.Raw() == "true" || g.Family == wire.Completions && value.Kind() != oif.Null) {
			return guardrails.ErrSurface
		}
	}
	return nil
}

func (g Inspection) Stream(window int, strict, translated bool) (*guardstream.Stream, error) {
	return guardstream.New(guardstream.Config{
		Engine: g.Engine, Masks: g.masks, Input: g.Input,
		RequestID: g.RequestID, Route: g.Route, InternalModel: g.InternalModel,
		Family: g.Family, Window: window, Strict: strict, Translated: translated,
		ToolContext: g.Context, Record: g.Record,
	})
}

type Input struct {
	Document  oif.Document
	Segments  []guardrails.Segment
	Decisions []guardrail.Evidence
	Recovery  []guardrails.Segment
}

func (g Inspection) InspectInput(ctx context.Context, document oif.Document, recoverable bool, recovered []string) (Input, error) {
	// Effective provider defaults may enable an unsupported stream surface.
	if err := g.checkStream(document); err != nil {
		return Input{Document: document}, err
	}
	surface, err := guardrails.NativeSurface(document, false)
	if err != nil {
		result, e := g.Engine.Unavailable()
		g.Record(result.Decisions)
		return Input{Document: document, Decisions: result.Decisions}, e
	}
	evaluation := guardrails.Evaluation{RequestID: g.RequestID, Route: g.Route, Phase: guardrail.Input, Segments: surface.Segments, InternalModel: g.InternalModel, WorkflowRecovery: recoverable}
	evaluation.CompressionExemptIDs = slices.Collect(func(yield func(string) bool) {
		for _, segment := range surface.Segments {
			if segment.Kind == guardrails.ToolResult && slices.Contains(recovered, segment.ToolCallID) && !yield(segment.ID) {
				return
			}
		}
	})
	result, err := g.Engine.Evaluate(ctx, evaluation, g.masks)
	g.Record(result.Decisions)
	output := Input{Document: document, Segments: result.Segments, Decisions: result.Decisions, Recovery: result.Recovery}
	if err != nil || !result.Changed {
		return output, err
	}
	output.Document, err = surface.Apply(result.Segments)
	return output, err
}

func segmentsOf(texts []operations.Text) []guardrails.Segment {
	segments := make([]guardrails.Segment, len(texts))
	for i, t := range texts {
		segments[i] = guardrails.Segment{ID: "s" + strconv.Itoa(i), Text: t.Value}
	}
	return segments
}

func (g Inspection) OperationInput(texts []operations.Text) ([]guardrail.Evidence, error) {
	segments := segmentsOf(texts)
	result, err := g.Engine.Evaluate(g.Context, guardrails.Evaluation{RequestID: g.RequestID, Route: g.Route, Phase: guardrail.Input, Segments: segments, InternalModel: g.InternalModel}, g.masks)
	g.Record(result.Decisions)
	g.Input = segments
	return result.Decisions, err
}

func (g Inspection) OperationSegments(texts []operations.Text) []guardrails.Segment {
	return segmentsOf(texts)
}

func (g Inspection) OperationOutput(texts []operations.Text) error {
	segments := segmentsOf(texts)
	result, err := g.Engine.Evaluate(g.Context, guardrails.Evaluation{RequestID: g.RequestID, Route: g.Route, Phase: guardrail.Output, Segments: segments, InternalModel: g.InternalModel}, nil)
	g.Record(result.Decisions)
	return err
}

func (g Inspection) InspectOutput(body []byte, doc oif.Document) ([]byte, oif.Document, error) {
	if !g.Engine.HasPhase(guardrail.Output) && !g.Engine.HasAction(guardrail.Input, guardrail.Mask) {
		return body, doc, nil
	}
	if !doc.Valid() {
		var err error
		doc, err = oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: guardrails.MaxContentBytes})
		if err != nil {
			return body, oif.Document{}, guardrails.ErrSurface
		}
	} else if doc.Len() > guardrails.MaxContentBytes {
		return body, doc, guardrails.ErrSurface
	}
	if g.Family == wire.Completions {
		choices, _ := doc.Root().Lookup("choices")
		for _, choice := range choices.Elements() {
			if value, ok := choice.Lookup("logprobs"); ok && value.Kind() != oif.Null {
				result, err := g.Engine.Unavailable(guardrail.Output)
				g.Record(result.Decisions)
				if err != nil {
					return body, doc, err
				}
				if g.Engine.HasAction(guardrail.Input, guardrail.Mask) {
					return body, doc, guardrails.ErrSurface
				}
			}
		}
	}
	surface, err := guardrails.NativeSurface(doc, true)
	if err != nil {
		result, e := g.Engine.Unavailable(guardrail.Output)
		g.Record(result.Decisions)
		return body, doc, e
	}
	changed := false
	segments := slices.Clone(surface.Segments)
	for i := range segments {
		value := g.masks.Restore(segments[i].Text)
		if value != segments[i].Text {
			segments[i].Text = value
			changed = true
		}
	}
	result, err := g.Engine.Evaluate(g.Context, guardrails.Evaluation{RequestID: g.RequestID, Route: g.Route, Phase: guardrail.Output, Segments: slices.Concat(segments, guardrails.InputProvenance(g.Input)), InternalModel: g.InternalModel}, g.masks)
	g.Record(result.Decisions)
	if err != nil {
		return body, doc, err
	}
	if result.Changed || changed {
		out, err := surface.Apply(result.Segments[:len(surface.Segments)])
		if err != nil {
			return body, doc, err
		}
		return out.Bytes(), out, nil
	}
	return body, doc, nil
}
