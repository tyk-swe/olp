package protocols

import (
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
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
