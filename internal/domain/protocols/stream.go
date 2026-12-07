package protocols

import (
	"errors"
	"io"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var errStreamDone = errors.New("terminal native event")

type docEmitter func(oif.Document, string) error

// Stream keeps the existing executor's backpressure and commitment boundary.
func Stream(encodedWire, target wire.Format, r io.Reader, maxEvent int, route string, emit wire.Emit) (*wire.Completion, error) {
	return StreamWithEvents(encodedWire, target, r, maxEvent, route, true, emit, nil)
}

func StreamWithEvents(encodedWire, target wire.Format, r io.Reader, maxEvent int, route string, includeUsage bool, emit wire.Emit, observe func(oif.Event) error, expectedCandidates ...int64) (*wire.Completion, error) {
	return streamWithEventsReasoning(encodedWire, target, r, maxEvent, route, includeUsage, emit, observe, ReasoningVisibility(target, nil), expectedCandidates...)
}

func streamWithEventsReasoning(encodedWire, target wire.Format, r io.Reader, maxEvent int, route string, includeUsage bool, emit wire.Emit, observe func(oif.Event) error, showReasoning bool, expectedCandidates ...int64) (*wire.Completion, error) {
	expected := int64(0)
	if len(expectedCandidates) != 0 {
		expected = expectedCandidates[0]
	}
	if encodedWire == wire.Chat && target == wire.Completions {
		return streamCompletionChat(r, maxEvent, route, includeUsage, emit, observe, expected)
	}
	native := encodedWire == target || encodedWire == wire.Gemini && target == wire.GeminiStream
	if encodedWire.Surface() == "native" && !native {
		return nil, protocolError("a native generation dialect is never translated")
	}
	var finish func(*wire.Completion) error
	var emitDoc docEmitter
	if !native {
		if supportsCandidates(encodedWire) && supportsCandidates(target) {
			translator := &candidateStream{
				source: encodedWire, target: target, route: route, limit: maxEvent,
				includeUsage: includeUsage, showReasoning: showReasoning, emit: emit,
				children: map[int]*streamTranslator{}, finishes: map[int]string{},
			}
			emitDoc, finish = translator.frameDoc, translator.finish
		} else {
			translator := newStreamTranslator(encodedWire, target, route, maxEvent, includeUsage, emit, showReasoning)
			emitDoc, finish = translator.frameDoc, translator.finish
		}
	}

	var c *wire.Completion
	var err error
	switch encodedWire {
	case wire.Completions, wire.Chat, wire.Responses:
		if emitDoc != nil {
			c, err = openai.StreamDocuments(encodedWire, target, r, maxEvent, route, true, func(doc oif.Document, done bool) error {
				if done {
					return nil
				}
				return emitDoc(doc, "")
			}, observe, expected)
		} else {
			c, err = openai.StreamMetadataEvents(encodedWire, target, r, maxEvent, route, includeUsage, emit, observe, expected)
		}
	case wire.MistralFIM:
		c, err = openai.StreamMetadataEvents(wire.MistralFIM, target, r, maxEvent, route, true, emit, observe)
	case wire.CohereChat:
		c, err = streamCohereEvents(r, maxEvent, emit, observe)
	case wire.Anthropic:
		c, err = streamAnthropicEvents(r, maxEvent, route, emit, emitDoc, observe)
	case wire.Gemini:
		c, err = streamGeminiEvents(r, maxEvent, route, emit, emitDoc, observe, expected)
	case wire.Bedrock:
		c, err = streamBedrockEvents(r, maxEvent, route, emit, emitDoc, observe, native)
	default:
		err = protocolError("unknown stream family")
	}
	if err != nil {
		return c, err
	}
	if finish != nil {
		err = finish(c)
	}
	return c, err
}

func AggregateTranslatedResponses(target wire.Format, r io.Reader, maxEvent int, route string, observe func(oif.Event) error) (*wire.Completion, error) {
	translator := newStreamTranslator(wire.Responses, target, route, maxEvent, true, func([]byte) error { return nil }, ReasoningVisibility(target, nil))
	translator.collectReasoning = true
	completion, err := openai.StreamDocuments(wire.Responses, target, r, maxEvent, route, true, func(doc oif.Document, done bool) error {
		if done {
			return nil
		}
		return translator.frameDoc(doc, "")
	}, observe)
	if err != nil {
		return completion, err
	}
	summary, err := translator.summary(completion)
	if err != nil {
		return nil, err
	}
	return &wire.Completion{
		Body: renderCompletion(summary, target, route, ReasoningVisibility(target, nil)), UpstreamID: summary.UpstreamID,
		ProviderModel: summary.ProviderModel, FinishReason: summary.FinishReason,
		OutputText: summary.OutputText, ReasoningText: summary.ReasoningText, Refusal: summary.Refusal, ToolCalls: summary.ToolCalls,
		Usage: summary.Usage, UsageComplete: summary.UsageComplete, Terminal: summary.Terminal,
		Failure: summary.Failure,
	}, nil
}

func eventFrame(event string, v any) []byte {
	payload := raw(v)
	extra := len(payload) + 8
	if event != "" {
		extra += len(event) + 8
	}
	out := make([]byte, 0, extra)
	if event != "" {
		out = append(out, "event: "...)
		out = append(out, event...)
		out = append(out, '\n')
	}
	out = append(out, "data: "...)
	out = append(out, payload...)
	return append(out, '\n', '\n')
}

func streamError(err error) error {
	if errors.Is(err, sse.ErrEventTooLarge) {
		return wire.ErrEventTooLarge
	}
	if framing, ok := errors.AsType[*sse.DecodeError](err); ok {
		return protocolError(framing.Detail)
	}
	return err
}

func emitObservedEvent(event oif.Event, observe func(oif.Event) error, parsed error, frame []byte, emit wire.Emit) error {
	if observe != nil {
		if err := observe(event); err != nil {
			return err
		}
	}
	if parsed != nil && !errors.Is(parsed, errStreamDone) {
		return parsed
	}
	if frame != nil {
		if err := emit(frame); err != nil {
			return err
		}
	}
	return parsed
}

func finishObservedStreamFrame(event oif.Event, doc oif.Document, kind string, emitNow bool, encoded []byte, observe func(oif.Event) error, emit wire.Emit, emitDoc docEmitter, parsed error) error {
	if emitDoc != nil {
		if observe != nil {
			if err := observe(event); err != nil {
				return err
			}
		}
		if parsed != nil && !errors.Is(parsed, errStreamDone) {
			return parsed
		}
		if emitNow {
			if err := emitDoc(doc, kind); err != nil {
				return err
			}
		}
		return parsed
	}
	return emitObservedEvent(event, observe, parsed, encoded, emit)
}
