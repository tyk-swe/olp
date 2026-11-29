package codecloak

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
)

func findCCHDigitsOffset(body []byte) (int, bool) {
	spanStart, spanEnd, ok := findBillingStringSpan(body)
	if !ok {
		return 0, false
	}
	rel, found := findCCHInBytes(body[spanStart:spanEnd])
	if !found {
		return 0, false
	}
	return spanStart + rel, true
}

func findCCHInBytes(raw []byte) (int, bool) {
	for pos := 0; pos < len(raw); {
		rel := bytes.Index(raw[pos:], []byte("cch="))
		if rel < 0 {
			return 0, false
		}
		digits := pos + rel + len("cch=")
		end := digits + claudeCCHLength
		if end < len(raw) && raw[end] == ';' && isLowerHex(raw[digits:end]) {
			return digits, true
		}
		pos = digits
	}
	return 0, false
}

func isLowerHex(b []byte) bool {
	if len(b) != claudeCCHLength {
		return false
	}
	for _, c := range b {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func findBillingStringSpan(body []byte) (int, int, bool) {
	s := cchScanner{body: body}
	s.skipWS()
	if s.pos >= len(body) || body[s.pos] != '{' {
		return 0, 0, false
	}
	s.pos++
	for {
		s.skipWS()
		if s.pos >= len(body) || body[s.pos] == '}' {
			return 0, 0, false
		}
		ks, ke, err := s.scanString()
		if err != nil {
			return 0, 0, false
		}
		s.skipWS()
		if !s.consume(':') {
			return 0, 0, false
		}
		s.skipWS()
		if bytes.Equal(body[ks:ke], []byte(`"system"`)) {
			return scanSystemFirstBillingSpan(body, s.pos)
		}
		if err := s.skipValue(); err != nil {
			return 0, 0, false
		}
		s.skipWS()
		if !s.consume(',') {
			return 0, 0, false
		}
	}
}

func scanSystemFirstBillingSpan(body []byte, start int) (int, int, bool) {
	s := cchScanner{body: body, pos: start}
	s.skipWS()
	if s.pos >= len(body) {
		return 0, 0, false
	}
	if body[s.pos] == '"' {
		vs, ve, err := s.scanString()
		if err != nil || !bytes.Contains(body[vs:ve], []byte(billingHeaderPrefix)) {
			return 0, 0, false
		}
		return vs, ve, true
	}
	if body[s.pos] != '[' {
		return 0, 0, false
	}
	s.pos++
	s.skipWS()
	if s.pos >= len(body) || body[s.pos] != '{' {
		return 0, 0, false
	}
	s.pos++
	for {
		s.skipWS()
		if s.pos >= len(body) || body[s.pos] == '}' {
			return 0, 0, false
		}
		ks, ke, err := s.scanString()
		if err != nil {
			return 0, 0, false
		}
		s.skipWS()
		if !s.consume(':') {
			return 0, 0, false
		}
		s.skipWS()
		if bytes.Equal(body[ks:ke], []byte(`"text"`)) && s.pos < len(body) && body[s.pos] == '"' {
			vs, ve, err := s.scanString()
			if err != nil || !bytes.Contains(body[vs:ve], []byte(billingHeaderPrefix)) {
				return 0, 0, false
			}
			return vs, ve, true
		}
		if err := s.skipValue(); err != nil {
			return 0, 0, false
		}
		s.skipWS()
		if !s.consume(',') {
			return 0, 0, false
		}
	}
}

type cchEdit struct{ start, end int }

type cchMember struct {
	start, end              int
	commaBefore, commaAfter int
	excluded                bool
}

type cchScanner struct {
	body  []byte
	pos   int
	edits []cchEdit
}

func normalizeCCHInput(body []byte) ([]byte, error) {
	if !json.Valid(body) {
		return nil, fmt.Errorf("invalid JSON body")
	}
	s := cchScanner{body: body}
	if err := s.parseValue(true); err != nil {
		return nil, err
	}
	s.skipWS()
	if s.pos != len(body) {
		return nil, fmt.Errorf("unexpected trailing data at %d", s.pos)
	}
	slices.SortFunc(s.edits, func(a, b cchEdit) int { return a.start - b.start })
	out := make([]byte, 0, len(body))
	last := 0
	for _, e := range s.edits {
		if e.start < last || e.end > len(body) {
			return nil, fmt.Errorf("overlapping cch edit at %d", e.start)
		}
		out = append(out, body[last:e.start]...)
		last = e.end
	}
	return append(out, body[last:]...), nil
}

func (s *cchScanner) parseValue(collect bool) error {
	s.skipWS()
	if s.pos >= len(s.body) {
		return fmt.Errorf("missing JSON value at %d", s.pos)
	}
	switch s.body[s.pos] {
	case '{':
		return s.parseObject(collect)
	case '[':
		return s.parseArray(collect)
	case '"':
		_, _, err := s.scanString()
		return err
	default:
		return s.skipLiteral()
	}
}

func (s *cchScanner) parseObject(collect bool) error {
	s.pos++
	s.skipWS()
	if s.consume('}') {
		return nil
	}
	var members []cchMember
	commaBefore := -1
	for {
		s.skipWS()
		mStart := s.pos
		ks, ke, err := s.scanString()
		if err != nil {
			return err
		}
		s.skipWS()
		if !s.consume(':') {
			return fmt.Errorf("missing colon at %d", s.pos)
		}
		s.skipWS()
		key := s.body[ks:ke]
		excluded := collect && isCCHExcludedKey(key)
		if collect && bytes.Equal(key, []byte(`"model"`)) && s.pos < len(s.body) && s.body[s.pos] == '"' {
			vs, ve, errStr := s.scanString()
			if errStr != nil {
				return errStr
			}
			s.addEdit(vs+1, ve-1)
		} else if err := s.parseValue(collect && !excluded); err != nil {
			return err
		}
		mEnd := s.pos
		s.skipWS()
		commaAfter := -1
		if s.consume(',') {
			commaAfter = s.pos - 1
		}
		members = append(members, cchMember{mStart, mEnd, commaBefore, commaAfter, excluded})
		if commaAfter >= 0 {
			commaBefore = commaAfter
			continue
		}
		if !s.consume('}') {
			return fmt.Errorf("missing object end at %d", s.pos)
		}
		break
	}
	if collect {
		s.recordExcludedEdits(members)
	}
	return nil
}

func (s *cchScanner) parseArray(collect bool) error {
	s.pos++
	s.skipWS()
	if s.consume(']') {
		return nil
	}
	for {
		if err := s.parseValue(collect); err != nil {
			return err
		}
		s.skipWS()
		if s.consume(',') {
			continue
		}
		if !s.consume(']') {
			return fmt.Errorf("missing array end at %d", s.pos)
		}
		return nil
	}
}

func (s *cchScanner) recordExcludedEdits(members []cchMember) {
	for start := 0; start < len(members); {
		if !members[start].excluded {
			start++
			continue
		}
		end := start
		for end+1 < len(members) && members[end+1].excluded {
			end++
		}
		switch {
		case end+1 < len(members):
			s.addEdit(members[start].start, members[end].commaAfter+1)
		case start > 0:
			s.addEdit(members[start].commaBefore, members[end].end)
		default:
			s.addEdit(members[start].start, members[end].end)
		}
		start = end + 1
	}
}

func (s *cchScanner) scanString() (int, int, error) {
	if s.pos >= len(s.body) || s.body[s.pos] != '"' {
		return 0, 0, fmt.Errorf("expected string at %d", s.pos)
	}
	start := s.pos
	s.pos++
	for s.pos < len(s.body) {
		switch s.body[s.pos] {
		case '\\':
			s.pos += 2
		case '"':
			s.pos++
			return start, s.pos, nil
		default:
			s.pos++
		}
	}
	return 0, 0, fmt.Errorf("unterminated string at %d", start)
}

func (s *cchScanner) skipLiteral() error {
	start := s.pos
	for s.pos < len(s.body) {
		switch s.body[s.pos] {
		case ',', '}', ']', ' ', '\t', '\r', '\n':
			if s.pos == start {
				return fmt.Errorf("missing literal at %d", start)
			}
			return nil
		default:
			s.pos++
		}
	}
	if s.pos == start {
		return fmt.Errorf("missing literal at %d", start)
	}
	return nil
}

func (s *cchScanner) skipValue() error {
	return s.parseValue(false)
}

func (s *cchScanner) addEdit(start, end int) {
	if start < end {
		s.edits = append(s.edits, cchEdit{start: start, end: end})
	}
}

func (s *cchScanner) skipWS() {
	for s.pos < len(s.body) {
		switch s.body[s.pos] {
		case ' ', '\t', '\r', '\n':
			s.pos++
		default:
			return
		}
	}
}

func (s *cchScanner) consume(c byte) bool {
	if s.pos < len(s.body) && s.body[s.pos] == c {
		s.pos++
		return true
	}
	return false
}

func isCCHExcludedKey(key []byte) bool {
	return bytes.Equal(key, []byte(`"max_tokens"`)) ||
		bytes.Equal(key, []byte(`"fallbacks"`)) ||
		bytes.Equal(key, []byte(`"fallback_credit_token"`))
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
