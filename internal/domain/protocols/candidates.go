package protocols

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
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

func translateCandidates(encodedWire, target wire.Format, body []byte, route string, showReasoning bool) ([]byte, error) {
	source, err := object(body)
	if err != nil {
		return nil, err
	}
	values := arr(source[candidateField(encodedWire)])
	if len(values) < 2 {
		return nil, nil
	}
	if !supportsCandidates(target) {
		return nil, protocolError("destination requires exactly one candidate")
	}
	var result Object
	translated := []json.RawMessage{}
	for i, value := range values {
		item, _ := object(value)
		index, ok := position(item["index"])
		if !ok {
			index = i
		}
		item["index"] = raw(0)
		source[candidateField(encodedWire)] = raw([]Object{item})
		var c *wire.Completion
		if encodedWire == wire.Chat {
			c, err = openai.DecodeChat(raw(source), route, target)
		} else {
			c, err = decodeGemini(raw(source), route, false)
		}
		if err != nil {
			return nil, err
		}
		out, _ := object(renderCompletion(c, target, route, showReasoning))
		items := arr(out[candidateField(target)])
		entry, _ := object(items[0])
		entry["index"] = raw(index)
		translated = append(translated, raw(entry))
		if result == nil {
			result = out
		}
	}
	result[candidateField(target)] = raw(translated)
	return raw(result), nil
}

type candidateStream struct {
	source, target  wire.Format
	route           string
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
	t := newStreamTranslator(m.source, m.target, m.route, m.limit, false, m.emit, m.showReasoning)
	t.candidateIndex = index
	t.suppressDone = true
	t.retained = &m.retained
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
	items := field(root, candidateField(m.source))
	id := valueStr(field(root, "id"))
	if m.source == wire.Gemini {
		id = valueStr(field(root, "responseId"))
	}
	for i := range items.Len() {
		item := items.Elem(i)
		index, ok := valuePosition(field(item, "index"))
		if !ok {
			index = i
		}
		child := m.child(index)
		if m.retained > m.limit {
			return wire.ErrEventTooLarge
		}
		reason := valueStr(field(item, "finish_reason"))
		if m.source == wire.Gemini {
			if r := valueStr(field(item, "finishReason")); r != "" {
				reason = geminiFinish(r)
			}
		}
		if reason != "" {
			m.finishes[index] = strings.Clone(reason)
		}
		if err := child.start(id); err != nil {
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
		if m.includeUsage && c.Usage != nil {
			if err := m.children[indices[0]].chat(nil, nil, c.Usage); err != nil {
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
