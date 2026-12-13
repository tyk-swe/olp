package openai

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var errStreamComplete = errors.New("terminal stream event delivered")

type responseProjectionError struct{ cause error }

func (e *responseProjectionError) Error() string { return e.cause.Error() }
func (e *responseProjectionError) Unwrap() error { return e.cause }

func IsResponseProjectionError(err error) bool {
	_, found := errors.AsType[*responseProjectionError](err)
	return found
}

// Stream decodes an upstream event stream for the family, validates each event,
// rewrites model names, and reports the completion summary.
func Stream(family wire.Format, r io.Reader, maxEventBytes int, route string) (*wire.Completion, error) {
	return stream(family, family, r, maxEventBytes, route, true, true, func([]byte) error { return nil }, nil, nil, 0)
}

func StreamMetadataEvents(family, target wire.Format, r io.Reader, maxEventBytes int, route string, includeUsage bool, emit wire.Emit, observe func(oif.Event) error, expectedChoices ...int64) (*wire.Completion, error) {
	expected := int64(0)
	if len(expectedChoices) != 0 {
		expected = expectedChoices[0]
	}
	return stream(family, target, r, maxEventBytes, route, includeUsage, false, emit, nil, observe, expected)
}

// StreamDocuments validates an upstream event stream and invokes emitDoc with
// each parsed document (or done=true for [DONE]) without serializing an SSE frame.
func StreamDocuments(family, target wire.Format, r io.Reader, maxEventBytes int, route string, includeUsage bool, emitDoc func(oif.Document, bool) error, observe func(oif.Event) error, expectedChoices ...int64) (*wire.Completion, error) {
	expected := int64(0)
	if len(expectedChoices) != 0 {
		expected = expectedChoices[0]
	}
	return stream(family, target, r, maxEventBytes, route, includeUsage, false, nil, emitDoc, observe, expected)
}

func stream(family, target wire.Format, r io.Reader, maxEventBytes int, route string, includeUsage, collect bool, emit wire.Emit, emitDoc func(oif.Document, bool) error, observe func(oif.Event) error, expected int64) (*wire.Completion, error) {
	var s streamer
	var encoded []byte
	var emitPendingDoc bool
	var pendingDoc oif.Document
	var pendingDone bool
	retain := func(frame []byte) error { encoded = frame; return nil }
	retainDoc := func(doc oif.Document, done bool) error {
		emitPendingDoc = true
		pendingDoc = doc
		pendingDone = done
		return nil
	}
	quotedRoute := wire.QuoteJSON(route)
	switch family {
	case wire.Completions, wire.Chat, wire.MistralFIM:
		cs := &chatStream{
			legacy: family == wire.Completions, exactUsage: target == wire.Completions,
			route: route, quotedRoute: quotedRoute, includeUsage: includeUsage, collect: collect,
			maxChoices: max(1, maxEventBytes/16), expected: expected, emit: retain,
		}
		if emitDoc != nil {
			cs.emitDoc = retainDoc
		}
		s = cs
	case wire.Responses:
		rs := &responsesStream{route: route, quotedRoute: quotedRoute, collect: collect, emit: retain}
		if emitDoc != nil {
			rs.emitDoc = retainDoc
		}
		s = rs
	default:
		return nil, errors.New("unknown request family")
	}
	var scratch oif.Parser
	needEvent := observe != nil
	sequence := uint64(0)
	err := sse.Decode(r, maxEventBytes, func(frame sse.Frame) error {
		doc, event, err := ParseStreamFrame(&scratch, family, frame, sequence, maxEventBytes, needEvent)
		if err != nil {
			return err
		}
		sequence++
		encoded = nil
		emitPendingDoc = false
		if doc.Valid() {
			frame.Data = doc.Raw()
		} else if needEvent {
			frame.Data = event.Control()
		}
		parsed := s.frame(frame, doc)
		projection, projectionFailed := errors.AsType[*responseProjectionError](parsed)
		if parsed != nil && !errors.Is(parsed, errStreamComplete) && !projectionFailed {
			return parsed
		}
		if observe != nil {
			if err := observe(event); err != nil {
				return err
			}
		}
		if projectionFailed {
			return projection
		}
		if emitDoc != nil && emitPendingDoc {
			if err := emitDoc(pendingDoc, pendingDone); err != nil {
				return err
			}
		} else if encoded != nil {
			if err := emit(encoded); err != nil {
				return err
			}
		}
		return parsed
	})
	completion, finishErr := s.finish()
	if err != nil && !errors.Is(err, errStreamComplete) {
		if errors.Is(err, sse.ErrEventTooLarge) {
			return completion, wire.ErrEventTooLarge
		}
		if framing, ok := errors.AsType[*sse.DecodeError](err); ok {
			return completion, &wire.ProtocolError{Detail: framing.Detail}
		}
		return completion, err
	}
	if finishErr == nil && emitDoc == nil && emit != nil {
		if cs, ok := s.(*chatStream); ok && !cs.done {
			if emitErr := emit([]byte("data: [DONE]\n\n")); emitErr != nil {
				return completion, emitErr
			}
		}
	}
	return completion, finishErr
}

type streamer interface {
	frame(sse.Frame, oif.Document) error
	finish() (*wire.Completion, error)
}

type chatCall struct {
	id              string
	name, arguments strings.Builder
}

type chatStream struct {
	legacy       bool
	exactUsage   bool
	includeUsage bool
	collect      bool
	maxChoices   int
	expected     int64
	route        string
	quotedRoute  string
	emit         wire.Emit
	emitDoc      func(oif.Document, bool) error
	done         bool
	finished     map[int64]bool
	text         strings.Builder
	reasoning    strings.Builder
	refusal      strings.Builder
	calls        map[int64]*chatCall
	callOrder    []int64
	c            wire.Completion
}

func (s *chatStream) frame(f sse.Frame, doc oif.Document) error {
	if f.Data == "[DONE]" {
		if err := s.checkFinishedChoices(); err != nil {
			return err
		}
		s.c.UsageComplete = s.c.Usage != nil
		s.done = true
		if s.emitDoc != nil {
			if err := s.emitDoc(oif.Document{}, true); err != nil {
				return err
			}
			return errStreamComplete
		}
		if err := s.emit([]byte("data: [DONE]\n\n")); err != nil {
			return err
		}
		return errStreamComplete
	}
	root := doc.Root()
	if root.Kind() != oif.Object {
		return &wire.ProtocolError{Detail: "chunk is not a JSON object"}
	}
	if errVal, present := root.Lookup("error"); present && errVal.Kind() != oif.Null {
		if upstream := errorObjectValue(errVal); upstream != nil {
			return upstream
		}
	}
	if s.c.UpstreamID == "" {
		if id, ok := wire.FieldString(root, "id"); ok {
			s.c.UpstreamID = strings.Clone(id)
		}
	}
	if s.c.ProviderModel == "" {
		if model, ok := wire.FieldString(root, "model"); ok {
			s.c.ProviderModel = strings.Clone(model)
		}
	}
	choices, hasChoices := root.Lookup("choices")
	choiceCount := 0
	if hasChoices && choices.Kind() != oif.Null {
		if choices.Kind() != oif.Array {
			return &wire.ProtocolError{Detail: "chunk choices is not an array"}
		}
		choiceCount = choices.Len()
		for i := range choiceCount {
			if err := s.choice(choices.Elem(i)); err != nil {
				return err
			}
		}
	}
	usageVal, _ := root.Lookup("usage")
	usage, err := chatUsageValue(usageVal, s.exactUsage)
	if err != nil {
		return err
	}
	if usage != nil {
		s.c.Usage = usage
		s.c.UsageComplete = s.expected <= 1 || s.checkFinishedChoices() == nil
	}
	if !s.includeUsage && usage != nil && choiceCount == 0 {
		return nil
	}
	if s.emitDoc != nil {
		return s.emitDoc(doc, false)
	}
	return s.emit(spliceChatFrame(doc.Raw(), root, s.quotedRoute, !s.includeUsage))
}

func (s *chatStream) choice(choice oif.Value) error {
	if choice.Kind() != oif.Object {
		return &wire.ProtocolError{Detail: "choice is not an object"}
	}
	identity, present := choice.Lookup("index")
	index, valid := wire.Count(identity)
	if (present || s.legacy) && !valid {
		return &wire.ProtocolError{Detail: "choice index is not a non-negative integer"}
	}
	if _, seen := s.finished[index]; !seen && len(s.finished) >= s.maxChoices {
		return &wire.ProtocolError{Detail: "stream exceeds the choice tracking limit"}
	}
	reason, _ := choice.Lookup("finish_reason")
	finish, hasFinish := reason.Chars()
	if finish == "" {
		hasFinish = false
	}
	delta, _ := choice.Lookup("delta")
	if delta.Presence() == oif.Present && delta.Kind() != oif.Object {
		return &wire.ProtocolError{Detail: "delta is not an object"}
	}
	value := chatContent(choice, delta, s.legacy)
	var content string
	if s.legacy {
		var hasContent bool
		content, hasContent = value.Chars()
		if value.Kind() != oif.Absent && !hasContent {
			return &wire.ProtocolError{Detail: "completion text is not a string"}
		}
	} else {
		content, _ = wire.ChatContentText(value)
	}
	refusalValue, _ := delta.Lookup("refusal")
	refusal, _ := refusalValue.Chars()
	reasoning := wire.ChatReasoningText(delta)
	hasReasoning := reasoning != ""
	calls, _ := delta.Lookup("tool_calls")
	hasNonEmptyData := hasFinish || content != "" || refusal != "" || hasReasoning || calls.Len() > 0
	if s.finished[index] && hasNonEmptyData {
		return &wire.ProtocolError{Detail: fmt.Sprintf("choice %d received data after its finish", index)}
	}
	if index == 0 {
		if s.collect {
			s.text.WriteString(content)
			s.reasoning.WriteString(reasoning)
			if state, ok := wire.FieldString(wire.Field(delta, "olp"), "reasoning_state"); ok {
				s.c.ReasoningState = strings.Clone(state)
			}
			s.refusal.WriteString(refusal)
		}
		for i := range calls.Len() {
			call := calls.Elem(i)
			if call.Kind() != oif.Object {
				return &wire.ProtocolError{Detail: "tool call delta is not an object"}
			}
			if !s.collect {
				continue
			}
			s.collectCall(call)
		}
	}
	if s.finished == nil {
		s.finished = map[int64]bool{}
	}
	s.finished[index] = s.finished[index] || hasFinish
	if hasFinish && index == 0 {
		s.c.FinishReason = strings.Clone(finish)
	}
	return nil
}

func chatContent(choice, delta oif.Value, legacy bool) oif.Value {
	if legacy {
		text, _ := choice.Lookup("text")
		return text
	}
	content, _ := delta.Lookup("content")
	return content
}

func (s *chatStream) collectCall(call oif.Value) {
	identity, _ := call.Lookup("index")
	index, _ := wire.Count(identity)
	if s.calls == nil {
		s.calls = map[int64]*chatCall{}
	}
	current := s.calls[index]
	if current == nil {
		current = &chatCall{}
		s.calls[index] = current
		s.callOrder = append(s.callOrder, index)
	}
	id, _ := call.Lookup("id")
	if text, _ := id.Text(); text != "" {
		current.id = text
	}
	function, _ := call.Lookup("function")
	name, _ := function.Lookup("name")
	if text, _ := name.Text(); text != "" {
		current.name.WriteString(text)
	}
	arguments, _ := function.Lookup("arguments")
	text, _ := arguments.Chars()
	current.arguments.WriteString(text)
}

func (s *chatStream) checkFinishedChoices() error {
	if int64(len(s.finished)) < s.expected {
		return &wire.ProtocolError{Detail: "[DONE] arrived before all requested choices", Truncated: true}
	}
	for index := range s.expected {
		if !s.finished[index] {
			return &wire.ProtocolError{Detail: fmt.Sprintf("[DONE] arrived before choice %d finished", index), Truncated: true}
		}
	}
	if !s.finished[0] {
		return &wire.ProtocolError{Detail: "[DONE] arrived before the first choice finished", Truncated: true}
	}
	for index, finished := range s.finished {
		if !finished {
			return &wire.ProtocolError{Detail: fmt.Sprintf("[DONE] arrived before choice %d finished", index), Truncated: true}
		}
	}
	return nil
}

func (s *chatStream) finish() (*wire.Completion, error) {
	s.c.OutputText = s.text.String()
	s.c.ReasoningText = s.reasoning.String()
	s.c.Refusal = s.refusal.String()
	for _, position := range s.callOrder {
		call := s.calls[position]
		s.c.ToolCalls = append(s.c.ToolCalls, wire.ToolCall{ID: call.id, Name: call.name.String(), Arguments: call.arguments.String()})
	}
	if !s.done {
		if s.checkFinishedChoices() == nil {
			s.c.UsageComplete = s.c.Usage != nil
			return &s.c, nil
		}
		if s.expected > 1 && s.c.UsageComplete && s.checkFinishedChoices() != nil {
			s.c.UsageComplete = false
		}
		return &s.c, &wire.ProtocolError{Detail: "stream ended before [DONE]", Truncated: true}
	}
	return &s.c, nil
}
