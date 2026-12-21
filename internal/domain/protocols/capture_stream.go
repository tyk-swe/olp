package protocols

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var errCaptureStream = errors.New("capture stream unavailable or incomplete")

type capturePart struct {
	text, name strings.Builder
	done       bool
}

// CaptureStream assembles complete fields by native identity. It never holds
// response frames and never modifies bytes delivered to the inference caller.
type CaptureStream struct {
	family               wire.Format
	limit                int
	output, tools        bool
	text, calls          map[string]*capturePart
	smallText            [8]*capturePart
	smallGroups          [8]uint8 // 0=absent, 1=open, 2=done
	textOrder, callOrder []string
	groups               map[string]bool
	textSize, toolSize   int
	terminal             bool
	anthropicFinished    bool
	geminiCallSequence   uint64
	parser               oif.Parser
	captureReader
}

func NewCaptureStream(f wire.Format, limit int, output, tools bool) *CaptureStream {
	return &CaptureStream{family: f, limit: limit, output: output, tools: tools, text: map[string]*capturePart{}, calls: map[string]*capturePart{}, groups: map[string]bool{}}
}

func (s *CaptureStream) setGroup(id string, done bool) {
	if _, exists := s.groups[id]; exists {
		s.groups[id] = done
		return
	}
	s.groups[strings.Clone(id)] = done
}

func (s *CaptureStream) part(id string, tool bool) *capturePart {
	parts, order := s.text, &s.textOrder
	if tool {
		parts, order = s.calls, &s.callOrder
	}
	if p := parts[id]; p != nil {
		return p
	}
	if len(id) > 256 || len(s.text)+len(s.calls) >= 2048 {
		s.invalid = true
		return &capturePart{}
	}
	owned := strings.Clone(id)
	p := &capturePart{}
	parts[owned] = p
	*order = append(*order, owned)
	if tool {
		s.toolSize += len(owned)
	} else {
		s.textSize += len(owned)
	}
	return p
}

func (s *CaptureStream) add(id, value string, tool, snapshot bool) {
	if s.invalid || (tool && !s.tools) || (!tool && !s.output) {
		return
	}
	if !snapshot && value == "" {
		if p := s.existingPart(id, tool); p != nil {
			return
		}
		if !tool {
			return
		}
	}
	p := s.part(id, tool)
	if len(value) > s.limit {
		s.invalid = true
		return
	}
	if snapshot {
		if p.text.Len() != 0 && p.text.String() != value {
			s.invalid = true
			return
		}
		if p.text.Len() == 0 && len(value) > 0 {
			p.text.WriteString(value)
			s.addSize(tool, len(value))
		}
	} else {
		if p.done && value != "" {
			s.invalid = true
			return
		}
		if p.text.Len()+len(value) > s.limit {
			s.invalid = true
			return
		}
		if len(value) > 0 {
			p.text.WriteString(value)
			s.addSize(tool, len(value))
		}
	}
	_ = s.bounds()
}

func (s *CaptureStream) existingPart(id string, tool bool) *capturePart {
	if tool {
		return s.calls[id]
	}
	return s.text[id]
}

func (s *CaptureStream) addSize(tool bool, delta int) {
	if tool {
		s.toolSize += delta
		return
	}
	s.textSize += delta
}

func (s *CaptureStream) tool(id, name, args string, snapshot, done bool) {
	if s.invalid || !s.tools {
		return
	}
	p := s.part(id, true)
	if name != "" {
		if !snapshot && (s.family == wire.Chat || s.family == wire.MistralFIM) {
			p.name.WriteString(name)
			s.toolSize += len(name)
		} else if p.name.Len() != 0 && p.name.String() != name {
			s.invalid = true
		} else if p.name.Len() == 0 {
			p.name.WriteString(name)
			s.toolSize += len(name)
		}
		if s.toolSize > s.limit {
			s.invalid = true
			return
		}
	}
	s.add(id, args, true, snapshot)
	p.done = p.done || done
}

func (s *CaptureStream) done(id string) {
	if p := s.text[id]; p != nil {
		p.done = true
	}
	if p := s.calls[id]; p != nil {
		p.done = true
	}
}

func (s *CaptureStream) bounds() error {
	if s.invalid || s.textSize > s.limit || s.toolSize > s.limit || len(s.groups) > 2048 {
		s.invalid = true
		return errCaptureStream
	}
	return nil
}

func trimASCII(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t') {
		end--
	}
	return b[start:end]
}

func (s *CaptureStream) Push(frame []byte) error {
	if s.invalid {
		return errCaptureStream
	}
	if len(frame) > 8<<20 {
		s.invalid = true
		return errCaptureStream
	}
	if s.family == wire.Bedrock {
		return s.pushBedrock(frame)
	}
	// Fast path for a single-line SSE data event ending with "\n\n": validate
	// UTF-8 during JSON lexing instead of scanning the frame multiple times.
	if len(frame) >= 7 && string(frame[:5]) == "data:" && frame[len(frame)-1] == '\n' && frame[len(frame)-2] == '\n' {
		body := frame[5 : len(frame)-2]
		if bytes.IndexByte(body, '\n') < 0 && bytes.IndexByte(body, '\r') < 0 {
			if err := s.pushSSEData(trimASCII(body), false); err != nil {
				return err
			}
			return s.bounds()
		}
	}
	if !utf8.Valid(frame) {
		s.invalid = true
		return errCaptureStream
	}
	remaining := normalizeCaptureFrame(frame)
	for len(remaining) > 0 {
		var event []byte
		if sep := bytes.Index(remaining, []byte("\n\n")); sep >= 0 {
			event = remaining[:sep]
			remaining = remaining[sep+2:]
		} else {
			event = remaining
			remaining = nil
		}
		if err := s.pushSSEEvent(event); err != nil {
			return err
		}
	}
	return s.bounds()
}

func (s *CaptureStream) pushBedrock(frame []byte) error {
	m, err := ReadBedrockEvent(bytes.NewReader(frame), len(frame))
	if err != nil {
		s.invalid = true
		return errCaptureStream
	}
	typ := m.Headers.Get(":message-type")
	kind := m.Headers.Get(":event-type")
	if typ == nil || typ.String() != "event" || kind == nil {
		s.invalid = true
		return errCaptureStream
	}
	doc, err := s.parser.ParseBytesView(m.Payload, captureLimits, false)
	if err != nil || doc.Root().Kind() != oif.Object {
		s.invalid = true
		return errCaptureStream
	}
	s.bedrock(kind.String(), doc.Root())
	return s.bounds()
}

func (s *CaptureStream) addSmallText(idx int, id, value string) {
	if s.invalid || !s.output || value == "" {
		return
	}
	var p *capturePart
	if idx >= 0 && idx < len(s.smallText) {
		p = s.smallText[idx]
		if p == nil {
			p = s.part(smallTextKeys[idx], false)
			s.smallText[idx] = p
		}
	} else {
		p = s.part(captureTextKey(idx, id), false)
	}
	if len(value) > s.limit || p.done || p.text.Len()+len(value) > s.limit {
		s.invalid = true
		return
	}
	p.text.WriteString(value)
	s.textSize += len(value)
	if s.textSize > s.limit {
		s.invalid = true
	}
}

func (s *CaptureStream) pushSSEEvent(event []byte) error {
	data, found := captureEventData(event)
	if !found {
		return nil
	}
	return s.pushSSEData(data, true)
}

func (s *CaptureStream) pushSSEData(data []byte, validUTF8 bool) error {
	if len(data) == 6 && string(data) == "[DONE]" {
		if s.family == wire.Completions || s.family == wire.Chat || s.family == wire.MistralFIM {
			if len(s.groups) == 0 {
				s.invalid = true
			}
			for _, done := range s.groups {
				if !done {
					s.invalid = true
				}
			}
			s.terminal = true
			return nil
		}
		s.invalid = true
		return errCaptureStream
	}
	doc, err := s.parser.ParseBytesView(data, captureLimits, validUTF8)
	if err != nil || doc.Root().Kind() != oif.Object {
		s.invalid = true
		return errCaptureStream
	}
	root := doc.Root()
	switch s.family {
	case wire.Completions:
		s.completions(root)
	case wire.Chat, wire.MistralFIM:
		s.chat(root)
	case wire.Responses:
		s.responses(root)
	case wire.Anthropic:
		s.anthropic(root)
	case wire.Gemini, wire.GeminiStream:
		s.gemini(root)
	case wire.CohereChat:
		s.cohere(root)
	default:
		s.invalid = true
	}
	return nil
}

func normalizeCaptureFrame(frame []byte) []byte {
	if bytes.IndexByte(frame, '\r') >= 0 && bytes.Contains(frame, []byte("\r\n")) {
		return bytes.ReplaceAll(frame, []byte("\r\n"), []byte("\n"))
	}
	return frame
}

func captureEventData(event []byte) ([]byte, bool) {
	if bytes.HasPrefix(event, []byte("data:")) && bytes.IndexByte(event, '\n') < 0 {
		return bytes.TrimSpace(event[5:]), true
	}
	var first []byte
	var joined bytes.Buffer
	var found bool
	for line := range bytes.SplitSeq(event, []byte{'\n'}) {
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		if !found {
			first = data
			found = true
			continue
		}
		if joined.Len() == 0 {
			joined.Write(first)
		}
		joined.WriteByte('\n')
		joined.Write(data)
	}
	if joined.Len() != 0 {
		return joined.Bytes(), true
	}
	return first, found
}

func (s *CaptureStream) Finish() (string, []json.RawMessage, error) {
	if s.bounds() != nil {
		return "", nil, errCaptureStream
	}
	for _, done := range s.groups {
		if !done {
			return "", nil, errCaptureStream
		}
	}
	if s.family == wire.Completions || s.family == wire.Chat || s.family == wire.MistralFIM || s.family == wire.Gemini || s.family == wire.GeminiStream {
		if len(s.groups) == 0 {
			return "", nil, errCaptureStream
		}
	}
	if s.family != wire.Gemini && s.family != wire.GeminiStream && !s.terminal {
		return "", nil, errCaptureStream
	}
	var texts []string
	for _, id := range s.textOrder {
		p := s.text[id]
		if !utf8.ValidString(p.text.String()) || (s.family == wire.Responses && !p.done) {
			return "", nil, errCaptureStream
		}
		if p.text.Len() != 0 {
			texts = append(texts, p.text.String())
		}
	}
	var calls []json.RawMessage
	size := 0
	for _, id := range s.callOrder {
		p := s.calls[id]
		if !p.done || p.name.Len() == 0 || !utf8.ValidString(p.text.String()) || !validCaptureJSON([]byte(p.text.String())) {
			return "", nil, errCaptureStream
		}
		raw, err := json.Marshal(map[string]any{"id": id, "name": p.name.String(), "arguments": json.RawMessage(p.text.String())})
		size += len(raw)
		if err != nil || size > s.limit {
			return "", nil, errCaptureStream
		}
		calls = append(calls, raw)
	}
	output := strings.Join(texts, "\n")
	if len(output) > s.limit {
		return "", nil, errCaptureStream
	}
	return output, calls, nil
}
