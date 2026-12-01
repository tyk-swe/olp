package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
)

// wire.ErrEventTooLarge marks a streamed event over the configured cap.

var errStreamComplete = errors.New("terminal stream event delivered")

// responseProjectionError carries a refusal after native Responses grammar and
// accounting have been validated. Native observers still own that evidence;
// client projection cannot undo provider work.
type responseProjectionError struct{ cause error }

func (e *responseProjectionError) Error() string { return e.cause.Error() }
func (e *responseProjectionError) Unwrap() error { return e.cause }

// IsResponseProjectionError reports a local overlay refusal after native
// Responses grammar and accounting have already been validated.
func IsResponseProjectionError(err error) bool {
	_, found := errors.AsType[*responseProjectionError](err)
	return found
}

// wire.Emit receives one encoded client frame. The first call marks the point of
// no return: callers commit the response to the client there.

// Stream decodes an upstream event stream for the family, validates each event,
// rewrites model names, and reports the completion summary.
// On failure, the partial summary preserves usage observed before the error.
func Stream(family wire.Format, r io.Reader, maxEventBytes int, route string) (*wire.Completion, error) {
	return stream(family, family, r, maxEventBytes, route, true, true, func([]byte) error { return nil }, nil, 0)
}

func StreamMetadataEvents(family, target wire.Format, r io.Reader, maxEventBytes int, route string, includeUsage bool, emit wire.Emit, observe func(oif.Event) error, expectedChoices ...int64) (*wire.Completion, error) {
	expected := int64(0)
	if len(expectedChoices) != 0 {
		expected = expectedChoices[0]
	}
	return stream(family, target, r, maxEventBytes, route, includeUsage, false, emit, observe, expected)
}

func stream(family, target wire.Format, r io.Reader, maxEventBytes int, route string, includeUsage, collect bool, emit wire.Emit, observe func(oif.Event) error, expected int64) (*wire.Completion, error) {
	var s streamer
	var encoded []byte
	retain := func(frame []byte) error { encoded = frame; return nil }
	switch family {
	case wire.Completions, wire.Chat, wire.MistralFIM:
		// Fill-in-the-middle streams chat completion chunks.
		// Bound distinct-choice bookkeeping as well as individual wire events.
		s = &chatStream{legacy: family == wire.Completions, exactUsage: target == wire.Completions, route: route, includeUsage: includeUsage, collect: collect, maxChoices: max(1, maxEventBytes/16), expected: expected, emit: retain}
	case wire.Responses:
		s = &responsesStream{route: route, collect: collect, emit: retain}
	default:
		return nil, errors.New("unknown request family")
	}
	sequence := uint64(0)
	err := sse.Decode(r, maxEventBytes, func(frame sse.Frame) error {
		event, err := LiftSSE(family, frame, sequence, maxEventBytes)
		if err != nil {
			return err
		}
		sequence++
		encoded = nil
		if event.Source().Valid() {
			frame.Data = event.Source().Raw()
		} else {
			frame.Data = event.Control()
		}
		parsed := s.frame(frame, event)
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
		if encoded != nil {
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
	return completion, finishErr
}

type streamer interface {
	frame(sse.Frame, oif.Event) error
	finish() (*wire.Completion, error)
}

type chatCall struct {
	id, name  string
	arguments strings.Builder
}

type chatStream struct {
	legacy       bool
	exactUsage   bool
	includeUsage bool
	collect      bool
	maxChoices   int
	expected     int64
	route        string
	emit         wire.Emit
	done         bool
	finished     map[int64]bool
	text         strings.Builder
	refusal      strings.Builder
	calls        map[int64]*chatCall
	callOrder    []int64
	c            wire.Completion
}

func (s *chatStream) frame(f sse.Frame, event oif.Event) error {
	if f.Data == "[DONE]" {
		if err := s.checkFinishedChoices(); err != nil {
			return err
		}
		s.c.UsageComplete = s.c.Usage != nil
		s.done = true
		if err := s.emit([]byte("data: [DONE]\n\n")); err != nil {
			return err
		}
		return errStreamComplete
	}
	fields := event.Source().Fields()
	if fields == nil {
		return &wire.ProtocolError{Detail: "chunk is not a JSON object"}
	}
	if raw, present := fields["error"]; present && !isNull(raw) {
		if upstream := errorObject(raw); upstream != nil {
			return upstream
		}
	}
	expected := "chat.completion.chunk"
	if s.legacy {
		expected = "text_completion"
	}
	if kind, ok := stringField(fields, "object"); ok && kind != expected {
		return &wire.ProtocolError{Detail: "unexpected object " + kind}
	}
	if s.c.UpstreamID == "" {
		s.c.UpstreamID, _ = stringField(fields, "id")
	}
	if s.c.ProviderModel == "" {
		s.c.ProviderModel, _ = stringField(fields, "model")
	}
	choices, _ := event.Source().Root().Lookup("choices")
	if choices.Kind() != oif.Array {
		return &wire.ProtocolError{Detail: "chunk has no choices array"}
	}
	items := choices.Elements()
	for _, item := range items {
		if err := s.choice(item); err != nil {
			return err
		}
	}
	usage, err := chatUsage(fields, s.exactUsage)
	if err != nil {
		return err
	}
	if usage != nil {
		s.c.Usage = usage
		s.c.UsageComplete = s.expected <= 1 || s.checkFinishedChoices() == nil
	}
	if !s.includeUsage {
		if usage != nil && len(items) == 0 {
			return nil
		}
		delete(fields, "usage")
	}
	if err := rewriteModel(fields, s.route); err != nil {
		return err
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return s.emit(append(append([]byte("data: "), encoded...), '\n', '\n'))
}

func (s *chatStream) choice(choice oif.Value) error {
	if choice.Kind() != oif.Object {
		return &wire.ProtocolError{Detail: "choice is not an object"}
	}
	identity, present := choice.Lookup("index")
	index, valid := chatIndex(identity)
	if (present || s.legacy) && !valid {
		return &wire.ProtocolError{Detail: "choice index is not a non-negative integer"}
	}
	if _, seen := s.finished[index]; !seen && len(s.finished) >= s.maxChoices {
		return &wire.ProtocolError{Detail: "stream exceeds the choice tracking limit"}
	}
	reason, _ := choice.Lookup("finish_reason")
	finish, hasFinish := reason.Chars()
	// TGI uses an empty string on nonterminal legacy completion chunks.
	if s.legacy && finish == "" {
		hasFinish = false
	}
	delta, _ := choice.Lookup("delta")
	if delta.Presence() == oif.Present && delta.Kind() != oif.Object {
		return &wire.ProtocolError{Detail: "delta is not an object"}
	}
	value := chatContent(choice, delta, s.legacy)
	content, hasContent := value.Chars()
	if s.legacy && value.Kind() != oif.Absent && !hasContent {
		return &wire.ProtocolError{Detail: "completion text is not a string"}
	}
	refusalValue, _ := delta.Lookup("refusal")
	refusal, hasRefusal := refusalValue.Chars()
	calls, _ := delta.Lookup("tool_calls")
	if s.finished[index] && (hasFinish || hasContent || hasRefusal || calls.Kind() == oif.Array) {
		return &wire.ProtocolError{Detail: fmt.Sprintf("choice %d received data after its finish", index)}
	}
	if index == 0 {
		if s.collect {
			s.text.WriteString(content)
			s.refusal.WriteString(refusal)
		}
		for _, call := range calls.Elements() {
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
	index, _ := chatIndex(identity)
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
		current.name = text
	}
	arguments, _ := function.Lookup("arguments")
	text, _ := arguments.Chars()
	current.arguments.WriteString(text)
}

func chatIndex(value oif.Value) (int64, bool) {
	if value.Kind() != oif.Number {
		return 0, false
	}
	index, err := strconv.ParseInt(value.Raw(), 10, 64)
	if err != nil || index < 0 {
		return 0, false
	}
	return index, true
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
	s.c.Refusal = s.refusal.String()
	for _, position := range s.callOrder {
		call := s.calls[position]
		s.c.ToolCalls = append(s.c.ToolCalls, wire.ToolCall{ID: call.id, Name: call.name, Arguments: call.arguments.String()})
	}
	if !s.done {
		if s.expected > 1 && s.c.UsageComplete && s.checkFinishedChoices() != nil {
			s.c.UsageComplete = false
		}
		return &s.c, &wire.ProtocolError{Detail: "stream ended before [DONE]", Truncated: true}
	}
	return &s.c, nil
}

type responsesStream struct {
	collect     bool
	route       string
	emit        wire.Emit
	done        bool
	terminalErr error
	c           *wire.Completion
	upstreamID  string
}

func (s *responsesStream) frame(f sse.Frame, event oif.Event) error {
	source := event.Source()
	fields := source.Fields()
	if fields == nil {
		return &wire.ProtocolError{Detail: "event is not a JSON object"}
	}
	kind, ok := stringField(fields, "type")
	if !ok || kind == "" || strings.ContainsAny(kind, "\r\n\x00") {
		return &wire.ProtocolError{Detail: "event has an invalid type"}
	}
	if f.Event != nil && *f.Event != kind {
		return &wire.ProtocolError{Detail: "event name disagrees with type"}
	}
	if kind == "error" {
		upstream := errorObject(fields["error"])
		if upstream == nil {
			upstream = &wire.UpstreamError{Message: "upstream reported an error"}
		}
		s.terminalErr, s.done = upstream, true
	}
	observed, err := observeResponseEventUsage(event, fields, kind)
	if err != nil {
		return err
	}
	if observed.lifecycle {
		source, err = s.applyLifecycle(event, source, kind, observed)
		if err != nil {
			return err
		}
	}
	if err := s.emit(encodeResponsesSSEFrame(f, kind, source.Raw())); err != nil {
		return err
	}
	if s.done {
		return errStreamComplete
	}
	return nil
}

func (s *responsesStream) applyLifecycle(event oif.Event, source oif.Document, kind string, observed responseEventUsage) (oif.Document, error) {
	response := observed.response
	id, present := event.Source().Lookup("/response/id")
	upstreamID, valid := id.Text()
	if s.upstreamID != "" && (!present || !valid || upstreamID != s.upstreamID) {
		return source, &wire.ProtocolError{Detail: "response identity changed during the stream"}
	}
	if present && valid && upstreamID != "" {
		s.upstreamID = upstreamID
	}
	if wire.IsTerminalResponseEvent(kind) {
		completion, err := responseSummaryWithUsage(response, observed.usage.Usage)
		if err != nil {
			return source, err
		}
		if !s.collect {
			completion.OutputText, completion.Refusal, completion.ToolCalls = "", "", nil
		}
		terminalErr := terminalResponseError(response)
		if terminalErr != nil && kind != "response.failed" {
			return source, terminalErr
		}
		if _, invalid := errors.AsType[*wire.ProtocolError](terminalErr); invalid {
			return source, terminalErr
		}
		if kind == "response.failed" && terminalErr == nil {
			terminalErr = &wire.UpstreamError{Message: "upstream reported a failed response"}
		}
		completion.UsageComplete = observed.usage.Complete
		completion.Terminal = true
		completion.Failure, _ = errors.AsType[*wire.UpstreamError](terminalErr)
		if completion.Usage == nil && s.c != nil {
			completion.Usage = s.c.Usage
		}
		s.c = completion
		s.terminalErr = terminalErr
		s.done = true
	} else if observed.usage.Usage != nil {
		if s.c == nil {
			s.c = &wire.Completion{}
		}
		if !s.c.UsageComplete {
			s.c.Usage = observed.usage.Usage
			s.c.UpstreamID, _ = stringField(response, "id")
			s.c.ProviderModel, _ = stringField(response, "model")
		}
	}
	if _, present := source.Lookup("/response/model"); present {
		bound, marshalErr := json.Marshal(s.route)
		if marshalErr != nil {
			return source, marshalErr
		}
		var err error
		source, err = oif.Apply(source, []oif.Change{{Pointer: "/response/model", Value: string(bound), Origin: oif.IdentityBinding, Reason: "published response model"}})
		if err != nil {
			return source, &responseProjectionError{cause: err}
		}
	}
	return source, nil
}

func encodeResponsesSSEFrame(f sse.Frame, kind string, encoded string) []byte {
	frame := make([]byte, 0, len(kind)+len(encoded)+48)
	if f.ID != nil {
		frame = append(frame, "id: "...)
		frame = append(frame, *f.ID...)
		frame = append(frame, '\n')
	}
	if f.RetryMS != nil {
		frame = append(frame, "retry: "...)
		frame = strconv.AppendUint(frame, *f.RetryMS, 10)
		frame = append(frame, '\n')
	}
	frame = append(frame, "event: "...)
	frame = append(frame, kind...)
	frame = append(frame, "\ndata: "...)
	frame = append(frame, strings.ReplaceAll(encoded, "\n", " ")...)
	return append(frame, '\n', '\n')
}

func (s *responsesStream) finish() (*wire.Completion, error) {
	if s.done && s.terminalErr != nil {
		return s.c, s.terminalErr
	}
	if !s.done || s.c == nil {
		return s.c, &wire.ProtocolError{Detail: "stream ended before the terminal response event", Truncated: true}
	}
	return s.c, s.terminalErr
}
