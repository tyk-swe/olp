package guardstream

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols/awsframe"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/guardrails"
)

type Config struct {
	Engine          *guardrails.Engine
	Masks           *guardrails.Masking
	Input           []guardrails.Segment
	RequestID       string
	Route           string
	InternalModel   bool
	Family          wire.Format
	Window          int
	MaxContentBytes int
	Strict          bool
	Translated      bool
	ToolContext     context.Context
	Record          func([]guardrail.Evidence)
}

type Stream struct {
	config            Config
	calls             map[string]*toolCall
	pending           [][]byte
	pendingBytes      int
	stream            *guardrails.Stream
	needsPostStream   bool
	holdTerminal      bool
	needsAsync        bool
	needsInlineTools  bool
	heldTerminal      [][]byte
	assembledOrder    []string
	assembledTexts    map[string]*strings.Builder
	assembledTools    []guardrails.Segment
	assembledBytes    int
	assembledOverflow bool
	maxContentBytes   int
	postDecisions     []guardrail.Evidence
}

func New(config Config) (*Stream, error) {
	s, err := guardrails.NewStream(config.Engine, config.request(), config.Window)
	if err != nil {
		return nil, err
	}
	if config.Engine.HasAction(guardrail.Input, guardrail.Mask) {
		s.Masking(config.Masks)
	}
	if !config.Strict {
		s.SegmentRewriter(func(frame []byte, texts map[string]string) ([]byte, error) {
			return config.rewriteFrame(frame, texts)
		})
	}
	maxBytes := config.MaxContentBytes
	if maxBytes <= 0 {
		maxBytes = guardrails.MaxContentBytes
	}
	return &Stream{
		stream:           s,
		config:           config,
		calls:            map[string]*toolCall{},
		needsPostStream:  config.Engine.HasPostStream(),
		holdTerminal:     config.Engine.HasBlockingPostStream(),
		needsAsync:       config.Engine.HasPhase(guardrail.OutputAsync),
		needsInlineTools: config.Engine.HasInlineStream() || config.Engine.HasAction(guardrail.Input, guardrail.Mask),
		assembledTexts:   map[string]*strings.Builder{},
		maxContentBytes:  maxBytes,
	}, nil
}

func (c Config) request() guardrails.Evaluation {
	return guardrails.Evaluation{RequestID: c.RequestID, Route: c.Route, InternalModel: c.InternalModel}
}

func (c Config) evaluation(segments []guardrails.Segment) guardrails.Evaluation {
	return guardrails.Evaluation{RequestID: c.RequestID, Route: c.Route, InternalModel: c.InternalModel, Phase: guardrail.OutputStream, Segments: segments}
}

func (g *Stream) Decisions() []guardrail.Evidence {
	return guardrail.MergeEvidence(g.stream.Decisions(), g.postDecisions)
}

func (g *Stream) needsAssemble() bool {
	return g.needsPostStream || g.needsAsync
}

func (g *Stream) accumulateText(id, text string, snapshot bool) {
	if !g.needsAssemble() || g.assembledOverflow {
		return
	}
	if !snapshot && text == "" {
		return
	}
	if snapshot {
		if existing, ok := g.assembledTexts[id]; ok {
			g.assembledBytes -= existing.Len()
			existing.Reset()
		}
	}
	if g.assembledBytes+len(text) > g.maxContentBytes {
		g.assembledOverflow = true
		return
	}
	b, ok := g.assembledTexts[id]
	if !ok {
		b = &strings.Builder{}
		g.assembledTexts[id] = b
		g.assembledOrder = append(g.assembledOrder, id)
	}
	b.WriteString(text)
	g.assembledBytes += len(text)
}

func (g *Stream) accumulateTool(seg guardrails.Segment) {
	if !g.needsAssemble() || g.assembledOverflow {
		return
	}
	if g.assembledBytes+len(seg.Text) > g.maxContentBytes {
		g.assembledOverflow = true
		return
	}
	g.assembledTools = append(g.assembledTools, seg)
	g.assembledBytes += len(seg.Text)
}

// AssembledSegments returns the accumulated text and tool-call segments and
// whether accumulation exceeded MaxContentBytes.
func (g *Stream) AssembledSegments() ([]guardrails.Segment, bool) {
	if g.assembledOverflow {
		return nil, true
	}
	total := g.assembledBytes
	segments := make([]guardrails.Segment, 0, len(g.assembledOrder)+len(g.assembledTools)+len(g.calls))
	for _, id := range g.assembledOrder {
		text := g.assembledTexts[id].String()
		if g.config.Masks != nil {
			text = g.config.Masks.Restore(text)
		}
		segments = append(segments, guardrails.Segment{ID: id, Role: guardrails.Assistant, Text: text})
	}
	segments = append(segments, g.assembledTools...)
	if !g.needsInlineTools && len(g.calls) > 0 {
		ids := make([]string, 0, len(g.calls))
		for id := range g.calls {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			call := g.calls[id]
			args := call.arguments()
			if g.config.Masks != nil {
				args = g.config.Masks.Restore(args)
			}
			total += len(args)
			if total > g.maxContentBytes {
				return nil, true
			}
			segments = append(segments, guardrails.Segment{
				ID:       "tool_" + id,
				Kind:     guardrails.ToolCall,
				ToolName: call.name,
				Text:     args,
				Role:     guardrails.Assistant,
			})
		}
	}
	return segments, false
}

func (g *Stream) filterTerminal(frames [][]byte) [][]byte {
	if !g.holdTerminal || len(frames) == 0 {
		return frames
	}
	ready := make([][]byte, 0, len(frames))
	for _, f := range frames {
		if Terminal(g.config.Family, f) {
			g.heldTerminal = append(g.heldTerminal, bytes.Clone(f))
			continue
		}
		ready = append(ready, f)
	}
	return ready
}

var anthropicPing = []byte("event: ping\ndata: {\"type\":\"ping\"}\n\n")

func (g *Stream) Push(ctx context.Context, frame []byte) ([][]byte, error) {
	// A provider pings for as long as a model is busy. A ping carries no
	// content, so it neither waits behind held frames nor fills the window.
	// Only the bare ping qualifies: nothing rides past inspection on one.
	if g.config.Family == wire.Anthropic && bytes.Equal(frame, anthropicPing) {
		return [][]byte{frame}, nil
	}
	touched, payload, err := g.collectTools(frame)
	if err != nil {
		return nil, err
	}
	if g.needsInlineTools && (touched || len(g.pending) > 0) {
		g.pendingBytes += len(frame)
		if g.pendingBytes > g.config.Window {
			return nil, guardrails.ErrSurface
		}
		g.pending = append(g.pending, bytes.Clone(frame))
		complete := len(g.calls) > 0
		for _, call := range g.calls {
			complete = complete && call.done
		}
		if !complete {
			return nil, nil
		}
		segments := []guardrails.Segment{}
		for id, call := range g.calls {
			args := call.arguments()
			if call.name == "" || !json.Valid([]byte(args)) {
				return nil, guardrails.ErrSurface
			}
			var data any
			if err := decodeJSON([]byte(args), &data); err != nil {
				return nil, guardrails.ErrSurface
			}
			encoded, _ := json.Marshal(data)
			arguments := g.config.Masks.Restore(string(encoded))
			segments = append(segments, guardrails.Segment{ID: "tool_" + id, Kind: guardrails.ToolCall, ToolName: call.name, Text: arguments, Role: guardrails.Assistant})
		}
		result, err := g.config.Engine.EvaluateInlineStream(g.config.ToolContext, g.config.evaluation(slices.Concat(segments, guardrails.InputProvenance(g.config.Input))), g.config.Masks)
		if g.config.Record != nil {
			g.config.Record(result.Decisions)
		}
		if err != nil {
			return nil, err
		}
		restoreChanged := false
		for _, segment := range segments {
			if after, ok := strings.CutPrefix(segment.ID, "tool_"); ok {
				original := g.calls[after].arguments()
				restoreChanged = restoreChanged || g.config.Masks.Restore(original) != original
			}
		}
		if result.Changed || restoreChanged {
			if g.config.Strict {
				return nil, guardrails.ErrSurface
			}
			for _, segment := range result.Segments {
				if strings.HasPrefix(segment.ID, "tool_") {
					if !json.Valid([]byte(segment.Text)) {
						return nil, guardrails.ErrSurface
					}
					g.calls[strings.TrimPrefix(segment.ID, "tool_")].setArguments(segment.Text)
				}
			}
			if err := g.rewriteTools(); err != nil {
				return nil, err
			}
		}
		if g.needsAssemble() {
			for _, segment := range result.Segments {
				if strings.HasPrefix(segment.ID, "tool_") {
					g.accumulateTool(segment)
				}
			}
		}
		var out [][]byte
		for _, pending := range g.pending {
			frames, err := g.pushText(ctx, pending, nil)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		}
		g.pending = nil
		g.pendingBytes = 0
		g.calls = map[string]*toolCall{}
		return g.filterTerminal(out), nil
	}
	if touched && !g.needsInlineTools && g.needsAssemble() && !g.assembledOverflow {
		toolBytes := 0
		for _, call := range g.calls {
			toolBytes += call.args.Len()
		}
		if g.assembledBytes+toolBytes > g.maxContentBytes {
			g.assembledOverflow = true
			g.calls = map[string]*toolCall{}
		}
	}
	out, err := g.pushText(ctx, frame, payload)
	if err != nil {
		return nil, err
	}
	return g.filterTerminal(out), nil
}

func (g *Stream) pushText(ctx context.Context, frame []byte, payload []byte) ([][]byte, error) {
	fields, err := g.config.frameFields(frame, payload)
	if err != nil {
		return nil, err
	}
	var deltas []guardrails.Delta
	var snapshots []guardrails.Segment
	var completed []string
	originals := map[string]string{}
	for _, field := range fields {
		if field.complete {
			completed = append(completed, field.id)
			if field.pointer == "" {
				continue
			}
		}
		if field.snapshot {
			g.accumulateText(field.id, field.text, true)
			originals[field.id] = field.text
			snapshots = append(snapshots, guardrails.Segment{ID: field.id, Role: guardrails.Assistant, Text: g.config.Masks.Restore(field.text)})
		} else {
			g.accumulateText(field.id, field.text, false)
			deltas = append(deltas, guardrails.Delta{ID: field.id, Text: field.text, Group: field.group})
		}
	}
	if len(snapshots) > 0 && g.needsInlineTools {
		result, err := g.config.Engine.EvaluateInlineStream(ctx, g.config.evaluation(snapshots), nil)
		if g.config.Record != nil {
			g.config.Record(result.Decisions)
		}
		if err != nil {
			return nil, err
		}
		changes := map[string]string{}
		for _, segment := range result.Segments {
			if segment.Text != originals[segment.ID] {
				changes[segment.ID] = segment.Text
			}
		}
		if len(changes) > 0 {
			if g.config.Strict {
				return nil, guardrails.ErrSurface
			}
			frame, err = g.config.rewriteFrame(frame, changes)
			if err != nil {
				return nil, err
			}
		}
	}
	return g.stream.PushSegments(ctx, frame, deltas, completed...)
}

func (g *Stream) Finish(ctx context.Context) ([][]byte, error) {
	if len(g.pending) > 0 {
		return nil, guardrails.ErrSurface
	}
	out, err := g.stream.Finish(ctx)
	if err != nil {
		return nil, err
	}
	out = g.filterTerminal(out)
	if g.needsPostStream {
		var res guardrails.Result
		var postErr error
		segments, overflow := g.AssembledSegments()
		if overflow {
			res, postErr = g.config.Engine.PostStreamOverflow()
		} else {
			eval := g.config.request()
			eval.Segments = slices.Concat(segments, guardrails.InputProvenance(g.config.Input))
			res, postErr = g.config.Engine.EvaluatePostStream(ctx, eval, g.config.Masks)
		}
		g.postDecisions = guardrail.MergeEvidence(g.postDecisions, res.Decisions)
		if g.config.Record != nil {
			g.config.Record(res.Decisions)
		}
		if postErr != nil {
			g.heldTerminal = nil
			return nil, postErr
		}
	}
	if len(g.heldTerminal) > 0 {
		out = append(out, g.heldTerminal...)
		g.heldTerminal = nil
	}
	return out, nil
}

// Terminal tells the parallel input check when it must finish before delivery.
// Only use substring checks to skip parsing. A model can quote event names.
func Terminal(family wire.Format, frame []byte) bool {
	switch family {
	case wire.Chat, wire.Completions:
		for line := range bytes.SplitSeq(frame, []byte("\n")) {
			if bytes.HasPrefix(line, []byte("data:")) && bytes.Equal(bytes.TrimSpace(line[5:]), []byte("[DONE]")) {
				return true
			}
		}
		return false
	case wire.Responses:
		return terminalSSE(frame, wire.IsTerminalResponseEvent)
	case wire.Anthropic:
		if !bytes.Contains(frame, []byte("message_stop")) && !bytes.Contains(frame, []byte(`\u`)) {
			return false
		}
		return terminalSSE(frame, func(kind string) bool { return kind == "message_stop" })
	case wire.Gemini, wire.GeminiStream:
		if !bytes.Contains(frame, []byte("finishReason")) && !bytes.Contains(frame, []byte("promptFeedback")) && !bytes.Contains(frame, []byte(`\u`)) {
			return false
		}
		doc, _, _, err := frameDocument(frame)
		if err != nil || doc == nil {
			return err != nil
		}
		candidates := wire.Field(doc.Root(), "candidates")
		for _, candidate := range candidates.Elements() {
			if reason, _ := wire.FieldString(candidate, "finishReason"); reason != "" {
				return true
			}
		}
		return candidates.Len() == 0 && wire.Present(wire.Field(doc.Root(), "promptFeedback"))
	case wire.Bedrock:
		if !bytes.Contains(frame, []byte("messageStop")) {
			return false
		}
		envelope, _, err := openFrame(family, frame)
		return err != nil || awsframe.Header(envelope.message, ":event-type") == "messageStop"
	}
	return false
}

func terminalSSE(frame []byte, terminal func(string) bool) bool {
	for line := range bytes.SplitSeq(frame, []byte("\n")) {
		if kind, ok := bytes.CutPrefix(line, []byte("event:")); ok && terminal(string(bytes.TrimSpace(kind))) {
			return true
		}
	}
	doc, _, _, err := frameDocument(frame)
	if err != nil || doc == nil {
		return err != nil
	}
	kind, _ := wire.FieldString(doc.Root(), "type")
	return terminal(kind)
}
