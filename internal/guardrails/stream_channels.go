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

func (s *Stream) releaseAmount(id string) int {
	amount := len(s.texts[id]) - s.sent[id] - s.lookbehind
	if s.request.completeSegments[id] || s.paused[id] && !s.pendingWords[id] {
		amount = len(s.texts[id]) - s.sent[id]
	}
	return amount
}

func (s *Stream) releaseAmounts() map[string]int {
	release := make(map[string]int, len(s.texts))
	for id := range s.texts {
		release[id] = s.releaseAmount(id)
	}
	return release
}

func (s *Stream) trimText(id string, n int) {
	if n == 0 {
		return
	}
	buf := s.texts[id]
	last, _ := utf8.DecodeLastRune(buf[:n])
	s.request.startsMidWord[id] = wordRune(last)
	remaining := copy(buf, buf[n:])
	s.texts[id] = buf[:remaining]
}

func (s *Stream) releaseText(id string, n int) {
	buf := s.texts[id]
	sent := s.sent[id]
	cut := sent + n
	if !s.paused[id] {
		s.trimText(id, cut)
		s.bytes -= sent
		delete(s.sent, id)
		return
	}
	start := max(0, cut-s.lookbehind)
	for start < cut && !utf8.RuneStart(buf[start]) {
		start++
	}
	s.trimText(id, start)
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
