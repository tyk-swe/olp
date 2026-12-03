package guardrails

import (
	"strings"
	"unicode/utf8"
)

// sent counts the immutable prefix of texts retained when a channel yields.
func (s *Stream) activate(group, id string) {
	if s.active == nil {
		s.active = map[string]string{}
		s.paused = map[string]bool{}
		s.sent = map[string]int{}
	}
	old := s.active[group]
	if id == old {
		return
	}
	if old != "" && !s.request.completeSegments[old] {
		s.paused[old] = true
		s.request.completeSegments[old] = true
	}
	if s.paused[id] {
		delete(s.paused, id)
		delete(s.request.completeSegments, id)
	}
	s.active[group] = id
}

func (s *Stream) completePrefix(prefix string) {
	for _, id := range s.ids {
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		delete(s.paused, id)
		s.request.completeSegments[id] = true
	}
}

func (s *Stream) releaseAmounts() map[string]int {
	release := make(map[string]int, len(s.texts))
	for id, text := range s.texts {
		amount := len(text) - s.sent[id] - s.lookbehind
		if s.request.completeSegments[id] {
			amount = len(text) - s.sent[id]
		}
		release[id] = amount
	}
	return release
}

func (s *Stream) releaseText(id string, n int) {
	text := s.texts[id]
	sent := s.sent[id]
	cut := sent + n
	if !s.paused[id] {
		s.texts[id] = text[cut:]
		s.bytes -= sent
		delete(s.sent, id)
		return
	}
	start := max(0, cut-s.lookbehind)
	for start < cut && !utf8.RuneStart(text[start]) {
		start++
	}
	retained := text[start:]
	if cut == len(text) {
		retained = strings.Clone(retained)
	}
	nextSent := cut - start
	s.texts[id] = retained
	s.sent[id] = nextSent
	s.bytes += nextSent - sent
}

func (s *Stream) dropPermanentSent() {
	for id, n := range s.sent {
		if n == 0 || !s.request.completeSegments[id] || s.paused[id] {
			continue
		}
		s.texts[id] = s.texts[id][n:]
		s.bytes -= n
		delete(s.sent, id)
	}
}
