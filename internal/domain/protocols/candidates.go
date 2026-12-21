package protocols

import (
	"bytes"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"slices"
	"strings"
	"sync"
)

func candidateField(family wire.Format) string {
	if family == wire.Chat {
		return "choices"
	}
	return "candidates"
}
func supportsCandidates(family wire.Format) bool {
	return family == wire.Chat || family == wire.Gemini || family == wire.GeminiStream
}

func translateCandidates(encodedWire, target wire.Format, doc oif.Document, route string, showReasoning bool, completion *wire.Completion, replay ReasoningReplay) ([]byte, error) {
	if !doc.Valid() {
		return nil, nil
	}
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, protocolError("expected response object")
	}
	candidates := wire.Field(root, candidateField(encodedWire))
	if candidates.Kind() != oif.Array || candidates.Len() < 2 {
		return nil, nil
	}
	if !supportsCandidates(target) {
		return nil, protocolError("destination requires exactly one candidate")
	}
	id := completion.UpstreamID
	if id == "" {
		id = wire.StringValue(wire.Field(root, "id"))
		if encodedWire == wire.Gemini {
			id = wire.StringValue(wire.Field(root, "responseId"))
		}
	}
	if id == "" {
		id = "olp_completion"
	}
	seen := make(map[int64]bool, candidates.Len())
	if target == wire.Chat {
		choices := make([]renderChatChoice, 0, candidates.Len())
		for i := range candidates.Len() {
			candidate, index, err := decodeCandidateForTranslation(encodedWire, candidates.Elem(i), i, seen)
			if err != nil {
				return nil, err
			}
			projectTurn(candidate, encodedWire, target, candidates.Elem(i), replay, showReasoning)
			choices = append(choices, renderChatCandidate(candidate, index, showReasoning))
		}
		return renderChatCandidates(id, route, completion.Usage, choices), nil
	}
	out := make([]renderGemCand, 0, candidates.Len())
	for i := range candidates.Len() {
		candidate, index, err := decodeCandidateForTranslation(encodedWire, candidates.Elem(i), i, seen)
		if err != nil {
			return nil, err
		}
		projectTurn(candidate, encodedWire, target, candidates.Elem(i), replay, showReasoning)
		out = append(out, renderGeminiCandidate(candidate, index, showReasoning))
	}
	return renderGeminiCandidates(id, route, completion.Usage, out), nil
}

func decodeCandidateForTranslation(encodedWire wire.Format, item oif.Value, i int, seen map[int64]bool) (*wire.Completion, int, error) {
	if encodedWire == wire.Chat {
		return decodeChatCandidateValue(item, i)
	}
	return decodeGeminiCandidateForTranslation(item, i, seen)
}

func decodeChatCandidateValue(choice oif.Value, position int) (*wire.Completion, int, error) {
	if choice.Kind() != oif.Object {
		return nil, 0, protocolError("choice is not an object")
	}
	indexValue := wire.Field(choice, "index")
	index, ok := wire.Position(indexValue)
	if !ok {
		if wire.Present(indexValue) {
			return nil, 0, protocolError("choice index must be a unique non-negative integer")
		}
		index = position
	}
	finish, ok := wire.String(wire.Field(choice, "finish_reason"))
	if !ok || finish == "" {
		return nil, 0, protocolError("choice has no terminal finish reason")
	}
	message := wire.Field(choice, "message")
	if message.Kind() != oif.Object {
		return nil, 0, protocolError("choice message is not an object")
	}
	if role, _ := wire.String(wire.Field(message, "role")); role != "assistant" {
		return nil, 0, protocolError("choice message role is not assistant")
	}
	c := &wire.Completion{FinishReason: finish}
	if content := wire.Field(message, "content"); wire.Present(content) {
		text, valid := wire.ChatContentText(content)
		if !valid {
			return nil, 0, protocolError("message content is not a string, array, or null")
		}
		c.OutputText = text
	}
	if refusal := wire.Field(message, "refusal"); wire.Present(refusal) {
		text, valid := refusal.Text()
		if !valid {
			return nil, 0, protocolError("message refusal is not a string or null")
		}
		c.Refusal = text
	}
	c.ReasoningText = wire.ChatReasoningText(message)
	calls := wire.Field(message, "tool_calls")
	if wire.Present(calls) {
		if calls.Kind() != oif.Array {
			return nil, 0, protocolError("message tool_calls is not an array")
		}
		for i := range calls.Len() {
			call := calls.Elem(i)
			if call.Kind() != oif.Object {
				return nil, 0, protocolError("tool call is not an object")
			}
			function := wire.Field(call, "function")
			name, _ := wire.String(wire.Field(function, "name"))
			arguments, _ := wire.String(wire.Field(function, "arguments"))
			id, _ := wire.String(wire.Field(call, "id"))
			c.ToolCalls = append(c.ToolCalls, wire.ToolCall{ID: id, Name: name, Arguments: arguments})
		}
	}
	if err := validateTranslatedToolCalls(c); err != nil {
		return nil, 0, err
	}
	return c, index, nil
}

func decodeGeminiCandidateForTranslation(value oif.Value, position int, seen map[int64]bool) (*wire.Completion, int, error) {
	c := &wire.Completion{}
	if err := decodeGeminiCandidateValue(value, position, false, seen, c); err != nil {
		return nil, 0, err
	}
	indexValue := wire.Field(value, "index")
	index, ok := wire.Position(indexValue)
	if !ok {
		index = position
	}
	if err := validateTranslatedToolCalls(c); err != nil {
		return nil, 0, err
	}
	return c, index, nil
}

func validateTranslatedToolCalls(c *wire.Completion) error {
	for _, call := range c.ToolCalls {
		if call.ID == "" || call.Name == "" {
			return protocolError("incomplete translated tool identity")
		}
		if _, err := object([]byte(call.Arguments)); err != nil {
			return protocolError("translated tool arguments must be a JSON object")
		}
	}
	return nil
}

type candidateStream struct {
	replay          ReasoningReplay
	source, target  wire.Format
	route, id       string
	limit, retained int
	includeUsage    bool
	showReasoning   bool
	emit            wire.Emit
	children        map[int]*streamTranslator
	finishes        map[int]string
}

func (m *candidateStream) child(index int) *streamTranslator {
	if t := m.children[index]; t != nil {
		return t
	}
	emitter := newStreamEmitter(m.target, m.route, false, m.emit, streamProjection{visible: m.showReasoning}, index, true)
	t := newStreamTranslatorWithEmitter(m.source, m.target, m.limit, m.showReasoning, emitter)
	t.retained = &m.retained
	t.turn = newTurnStream(m.replay, false)
	m.children[index] = t
	m.retained += 128
	return t
}

func (m *candidateStream) frameDoc(doc oif.Document, _ string) error {
	if !doc.Valid() {
		return nil
	}
	root := doc.Root()
	if root.Kind() != oif.Object {
		return protocolError("invalid translated event")
	}
	items := wire.Field(root, candidateField(m.source))
	if m.id == "" && len(m.children) == 0 {
		field := "id"
		if m.source == wire.Gemini {
			field = "responseId"
		}
		m.id = strings.Clone(wire.StringValue(wire.Field(root, field)))
	}
	for i := range items.Len() {
		item := items.Elem(i)
		index, ok := wire.Position(wire.Field(item, "index"))
		if !ok {
			index = i
		}
		child := m.child(index)
		if m.retained > m.limit {
			return wire.ErrEventTooLarge
		}
		reason := wire.StringValue(wire.Field(item, "finish_reason"))
		if m.source == wire.Gemini {
			if r := wire.StringValue(wire.Field(item, "finishReason")); r != "" {
				reason = geminiFinish(r)
			}
		}
		if reason != "" {
			m.finishes[index] = strings.Clone(reason)
		}
		if err := child.start(m.id); err != nil {
			return err
		}
		if m.source == wire.Chat {
			if err := child.chatChoiceVal(item); err != nil {
				return err
			}
		} else if err := child.geminiCandidateVal(item); err != nil {
			return err
		}
	}
	return nil
}

func (m *candidateStream) finish(c *wire.Completion) error {
	if len(m.children) == 0 {
		m.child(0)
	}
	indices := make([]int, 0, len(m.children))
	for i := range m.children {
		indices = append(indices, i)
	}
	slices.Sort(indices)
	for i, index := range indices {
		summary := *c
		summary.Usage = nil
		if reason := m.finishes[index]; reason != "" {
			summary.FinishReason = reason
		}
		if m.target != wire.Chat && i == len(indices)-1 {
			summary.Usage = c.Usage
		}
		if err := m.children[index].finish(&summary); err != nil {
			return err
		}
	}
	if m.target == wire.Chat {
		chat, ok := m.children[indices[0]].emitter.(*chatEmitter)
		if ok && m.includeUsage && c.Usage != nil {
			if err := chat.chat(nil, nil, c.Usage); err != nil {
				return err
			}
		}
		return m.emit([]byte("data: [DONE]\n\n"))
	}
	return nil
}

func geminiFinish(reason string) string {
	switch reason {
	case "MAX_TOKENS":
		return "length"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "MODEL_ARMOR", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION":
		return "content_filter"
	}
	return "stop"
}

func (t *streamTranslator) refusalDelta(text string) error {
	if text == "" {
		return nil
	}
	if err := t.start(t.id); err != nil {
		return err
	}
	t.refused = true
	emitter, ok := t.emitter.(interface{ refusalDelta(string) error })
	if !ok {
		return t.textDelta(text)
	}
	if err := t.reserve(len(text)); err != nil {
		return err
	}
	t.refusal.WriteString(text)
	return emitter.refusalDelta(text)
}

func (t *chatEmitter) refusalDelta(text string) error {
	return t.emitChatDeltaString("refusal", text)
}

func (t *responsesEmitter) refusalDelta(text string) error {
	if t.refusalBlock == nil {
		index := t.nextBlock
		t.nextBlock++
		t.refusalBlock = &index
		item := Object{"id": raw("ref_" + t.id), "type": raw("message"), "role": raw("assistant"), "status": raw("in_progress"), "content": raw([]any{})}
		if e := t.send("response.output_item.added", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.output_item.added"), "output_index": raw(index), "item": raw(item)}); e != nil {
			return e
		}
		if e := t.send("response.content_part.added", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.content_part.added"), "output_index": raw(index), "item_id": raw("ref_" + t.id), "content_index": raw(0), "part": raw(Object{"type": raw("refusal"), "refusal": raw("")})}); e != nil {
			return e
		}
	}
	return t.send("response.refusal.delta", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.refusal.delta"), "item_id": raw("ref_" + t.id), "output_index": raw(*t.refusalBlock), "content_index": raw(0), "delta": raw(text)})
}

func (t *responsesEmitter) finishRefusal(index int, refusal string) (Object, error) {
	if e := t.send("response.refusal.done", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.refusal.done"), "item_id": raw("ref_" + t.id), "output_index": raw(index), "content_index": raw(0), "refusal": raw(refusal)}); e != nil {
		return nil, e
	}
	part := Object{"type": raw("refusal"), "refusal": raw(refusal)}
	if e := t.send("response.content_part.done", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.content_part.done"), "item_id": raw("ref_" + t.id), "output_index": raw(index), "content_index": raw(0), "part": raw(part)}); e != nil {
		return nil, e
	}
	return Object{"id": raw("ref_" + t.id), "type": raw("message"), "role": raw("assistant"), "status": raw("completed"), "content": raw([]Object{part})}, nil
}

var meaningfulParserPool = sync.Pool{
	New: func() any { return new(oif.Parser) },
}

// MeaningfulFrame distinguishes model output from protocol setup, heartbeats,
// and usage-only events. Performance measurements use delivered output only.
func MeaningfulFrame(family wire.Format, frame []byte) bool {
	p, _ := meaningfulParserPool.Get().(*oif.Parser)
	defer meaningfulParserPool.Put(p)
	for line := range bytes.SplitSeq(frame, []byte{'\n'}) {
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		if len(data) == 0 || data[0] != '{' {
			continue
		}
		doc, err := p.ParseBytesView(data, oif.Limits{AllowDuplicateKeys: true}, false)
		if err != nil || doc.Root().Kind() != oif.Object {
			continue
		}
		if meaningfulObject(family, doc.Root()) {
			return true
		}
	}
	return false
}

func meaningfulObject(family wire.Format, root oif.Value) bool {
	switch family.Surface() {
	case "anthropic":
		delta := wire.Field(root, "delta")
		block := wire.Field(root, "content_block")
		return wire.StringValue(wire.Field(delta, "text")) != "" ||
			wire.StringValue(wire.Field(delta, "partial_json")) != "" ||
			wire.StringValue(wire.Field(block, "text")) != "" ||
			wire.StringValue(wire.Field(block, "type")) == "tool_use"
	case "gemini":
		candidates := wire.Field(root, "candidates")
		for i := range candidates.Len() {
			content := wire.Field(candidates.Elem(i), "content")
			parts := wire.Field(content, "parts")
			for j := range parts.Len() {
				part := parts.Elem(j)
				if wire.Field(part, "thought").Raw() != "true" &&
					(wire.StringValue(wire.Field(part, "text")) != "" || wire.Present(wire.Field(part, "functionCall"))) {
					return true
				}
			}
		}
		return false
	default:
		if family == wire.Responses {
			if wire.StringValue(wire.Field(root, "delta")) != "" {
				return true
			}
			return wire.StringValue(wire.Field(wire.Field(root, "item"), "type")) == "function_call"
		}
		choices := wire.Field(root, "choices")
		for i := range choices.Len() {
			choice := choices.Elem(i)
			if family == wire.Completions && wire.StringValue(wire.Field(choice, "text")) != "" {
				return true
			}
			delta := wire.Field(choice, "delta")
			if wire.StringValue(wire.Field(delta, "content")) != "" ||
				wire.StringValue(wire.Field(delta, "refusal")) != "" ||
				wire.Field(delta, "tool_calls").Len() > 0 {
				return true
			}
		}
		return false
	}
}
