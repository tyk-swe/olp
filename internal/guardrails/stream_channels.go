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
	}
	delete(s.paused, id)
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
		if s.request.completeSegments[id] || s.paused[id] && !s.pendingWords[id] {
			amount = len(text) - s.sent[id]
		}
		release[id] = amount
	}
	return release
}

func (s *Stream) trimText(id string, n int) {
	if n == 0 {
		return
	}
	last, _ := utf8.DecodeLastRuneInString(s.texts[id][:n])
	s.request.startsMidWord[id] = wordRune(last)
	s.texts[id] = s.texts[id][n:]
}

func (s *Stream) releaseText(id string, n int) {
	text := s.texts[id]
	sent := s.sent[id]
	cut := sent + n
	if !s.paused[id] {
		s.trimText(id, cut)
		s.bytes -= sent
		delete(s.sent, id)
		return
	}
	start := max(0, cut-s.lookbehind)
	for start < cut && !utf8.RuneStart(text[start]) {
		start++
	}
	s.trimText(id, start)
	if cut == len(text) {
		s.texts[id] = strings.Clone(s.texts[id])
	}
	nextSent := cut - start
	s.sent[id] = nextSent
	s.bytes += nextSent - sent
}

func (s *Stream) dropPermanentSent() {
	for id, n := range s.sent {
		if n == 0 || !s.request.completeSegments[id] || s.paused[id] {
			continue
		}
		s.trimText(id, n)
		s.bytes -= n
		delete(s.sent, id)
	}
}
