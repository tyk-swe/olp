package protocols

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type streamCall struct {
	id, name     string
	arguments    strings.Builder
	argumentEnds []int
}

type streamTranslator struct {
	source, target           wire.Format
	emitter                  streamEmitter
	turn                     *turnStream
	limit, size              int
	retained                 *int
	showReasoning            bool
	collectReasoning         bool
	started                  bool
	id                       string
	text, reasoning, refusal strings.Builder
	calls                    map[int]*streamCall
	responses                responsesStreamDecoder
	refused                  bool
	geminiParts              int
}

func newStreamTranslator(source, target wire.Format, route string, limit int, includeUsage bool, emit wire.Emit, projection streamProjection) *streamTranslator {
	return newStreamTranslatorWithEmitter(source, target, limit, projection.visible, newStreamEmitter(target, route, includeUsage, emit, projection, 0, false))
}

func newStreamTranslatorWithEmitter(source, target wire.Format, limit int, showReasoning bool, emitter streamEmitter) *streamTranslator {
	t := &streamTranslator{
		source: source, target: target, emitter: emitter, limit: limit, showReasoning: showReasoning,
		calls: map[int]*streamCall{},
	}
	if source == wire.Responses {
		t.responses.messages = map[int]responseMessage{}
	}
	return t
}

type bufferedToolEmitter interface {
	toolOpened(index int) bool
	emitToolBlock(index int, call *streamCall, partial string) error
}

func (t *streamTranslator) start(id string) error {
	if t.started {
		return nil
	}
	t.started = true
	if id == "" {
		t.id = "olp_stream"
	} else {
		t.id = strings.Clone(id)
	}
	return t.emitter.start(t.id)
}

func (t *streamTranslator) reserve(n int) error {
	used := &t.size
	if t.retained != nil {
		used = t.retained
	}
	*used += n
	if *used > t.limit {
		return wire.ErrEventTooLarge
	}
	return nil
}

func (t *streamTranslator) textDelta(text string) error {
	if text == "" {
		return nil
	}
	if e := t.start(""); e != nil {
		return e
	}
	if t.source == wire.Responses || t.target == wire.Responses || t.collectReasoning || t.turn != nil && t.source == wire.Chat {
		if err := t.reserve(len(text)); err != nil {
			return err
		}
		if t.target != wire.Responses {
			t.text.WriteString(text)
		}
	}
	return t.emitter.textDelta(text)
}

func (t *streamTranslator) toolDelta(index int, id, name, args string) error {
	if e := t.start(""); e != nil {
		return e
	}
	call := t.calls[index]
	if call == nil {
		if e := t.reserve(64); e != nil {
			return e
		}
		call = &streamCall{}
		t.calls[index] = call
	}
	// Repeating a complete Chat ID adds no retained bytes or new fragment.
	if id == call.id {
		id = ""
	}
	if id != "" {
		if call.id == "" {
			call.id = strings.Clone(id)
		} else {
			call.id += id
		}
	}
	if name != "" {
		if call.name == "" {
			call.name = strings.Clone(name)
		} else {
			call.name += name
		}
	}
	if e := t.reserve(len(args) + len(id) + len(name)); e != nil {
		return e
	}
	call.arguments.WriteString(args)
	if t.bufferedTools() != nil {
		if args != "" {
			if err := t.reserve(strconv.IntSize / 8); err != nil {
				return err
			}
			call.argumentEnds = append(call.argumentEnds, call.arguments.Len())
		}
		return nil
	}
	return t.emitter.toolDelta(index, call, wire.ToolCall{ID: id, Name: name, Arguments: args})
}

func (t *streamTranslator) bufferedTools() bufferedToolEmitter {
	if t.source != wire.Chat {
		return nil
	}
	emitter, _ := t.emitter.(bufferedToolEmitter)
	return emitter
}

func (t *streamTranslator) closeEmptyTool(index int) error {
	if call := t.calls[index]; call != nil && call.arguments.Len() == 0 {
		return t.toolDelta(index, "", "", "{}")
	}
	return nil
}

func (t *streamTranslator) finishTool(index int, call *streamCall) error {
	if call.id == "" || call.name == "" {
		return protocolError("incomplete translated tool call")
	}
	blocks := t.bufferedTools()
	if blocks != nil && blocks.toolOpened(index) {
		return nil
	}
	if call.arguments.Len() == 0 {
		if err := t.toolDelta(index, "", "", "{}"); err != nil {
			return err
		}
	}
	arguments := call.arguments.String()
	if _, err := object([]byte(arguments)); err != nil {
		return protocolError("incomplete translated tool arguments")
	}
	if blocks == nil {
		return nil
	}
	start := 0
	for _, end := range call.argumentEnds {
		if err := blocks.emitToolBlock(index, call, arguments[start:end]); err != nil {
			return err
		}
		start = end
	}
	call.argumentEnds = nil
	return nil
}

func (t *streamTranslator) summary(c *wire.Completion) (*wire.Completion, error) {
	summary := *c
	summary.UpstreamID = t.id
	summary.OutputText = t.text.String()
	if responses, ok := t.emitter.(*responsesEmitter); ok {
		summary.OutputText = responses.text.String()
	}
	summary.ReasoningText = t.reasoning.String()
	summary.Refusal = t.refusal.String()
	if t.refused && summary.FinishReason == "stop" && t.target.Surface() != "openai" {
		summary.FinishReason = "content_filter"
	}
	summary.ToolCalls = nil
	for _, i := range slices.Sorted(maps.Keys(t.calls)) {
		call := t.calls[i]
		if err := t.finishTool(i, call); err != nil {
			return nil, err
		}
		summary.ToolCalls = append(summary.ToolCalls, wire.ToolCall{ID: call.id, Name: call.name, Arguments: call.arguments.String()})
	}
	if len(summary.ToolCalls) > 0 && summary.FinishReason == "stop" {
		summary.FinishReason = "tool_calls"
	}
	t.turn.project(&summary, t.source, t.target, t.showReasoning)
	return &summary, nil
}

func (t *streamTranslator) finish(c *wire.Completion) error {
	if e := t.start(c.UpstreamID); e != nil {
		return e
	}
	summary, err := t.summary(c)
	if err != nil {
		return err
	}
	return t.emitter.finish(summary, t.calls)
}
