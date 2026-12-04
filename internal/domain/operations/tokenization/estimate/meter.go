package estimate

import "unicode/utf8"

const (
	ExactBytes = 32 << 10
	minSample  = ExactBytes / 8
	scanWindow = 2 << 10
)

type Meter struct {
	counter    Counter
	encoding   *Encoding
	budget     int
	tokens     int64
	exactBytes int64
	tailBytes  int64
	heuristic  int64
}

func (c Counter) Meter() Meter {
	m := Meter{counter: c}
	if c.encoding != nil && c.encoding.load() == nil {
		m.encoding, m.budget = c.encoding, ExactBytes
	}
	return m
}

func (m *Meter) Add(text string) { m.add(text, 0, -1) }

func (m *Meter) add(text string, rest, heuristic int64) {
	if text == "" && rest == 0 {
		return
	}
	if m.encoding == nil {
		m.heuristic += measured(text, heuristic)
		return
	}
	var covered int
	if m.tailBytes == 0 && m.budget > 0 {
		var n int
		n, covered, _ = m.encoding.countPrefix(prefixOf(text, m.budget+scanWindow), m.budget)
		m.tokens += int64(n)
		m.exactBytes += int64(covered)
		m.budget -= covered
	}
	if covered < len(text) || rest > 0 {
		if m.exactBytes == 0 {
			m.encoding = nil
			m.heuristic += measured(text, heuristic)
			return
		}
		m.tailBytes += int64(len(text)-covered) + rest
	}
}

func (m *Meter) Total() (int64, Provenance) {
	if m.encoding == nil {
		return m.counter.scale(m.heuristic)
	}
	if m.tailBytes == 0 {
		return m.tokens, ProvenanceTokenizer
	}
	if m.exactBytes < minSample {
		return addBounded(m.tokens, HeuristicBytesTokens(int(m.tailBytes))), ProvenanceHeuristic
	}
	tail := (m.tailBytes*m.tokens + m.exactBytes - 1) / m.exactBytes
	return m.tokens + tail, ProvenanceCalibrated
}

func measured(text string, known int64) int64 {
	if known >= 0 {
		return known
	}
	return HeuristicTokens(text)
}

func prefixOf(text string, n int) string {
	if n >= len(text) {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}
