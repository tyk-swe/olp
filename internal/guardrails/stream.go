package guardrails

import (
	"context"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"slices"
	"strings"
	"unicode/utf8"
)

// Stream holds original frames until no finite-width detector can match text
// spanning them. Successful strict frames are emitted byte-for-byte. The
// adapter supplies text deltas from its native inspection contract.
type Stream struct {
	engine       *Engine
	request      Evaluation
	window       int
	lookbehind   int
	bytes        int
	texts        map[string]string
	ids          []string
	frames       []heldFrame
	decisions    []guardrail.Evidence
	rewrite      func([]byte, map[string]string) ([]byte, error)
	masks        *Masking
	active       map[string]string
	paused       map[string]bool
	sent         map[string]int
	pendingWords map[string]bool
}
type heldFrame struct {
	frame     []byte
	textBytes map[string]int
}

// SegmentRewriter changes only the named text fields in a native frame.
func (s *Stream) SegmentRewriter(rewrite func([]byte, map[string]string) ([]byte, error)) {
	s.rewrite = rewrite
}

func (s *Stream) Masking(masks *Masking) { s.masks = masks; s.lookbehind = max(s.lookbehind, 64) }

func NewStream(engine *Engine, request Evaluation, window int) (*Stream, error) {
	if err := engine.ValidateStream(window); err != nil {
		return nil, err
	}
	width := 0
	if engine != nil {
		for _, r := range engine.entries {
			if r.entry.Phase == guardrail.OutputStream {
				width = max(width, r.detector.width()+utf8.UTFMax)
			}
		}
	}
	request.Phase = guardrail.OutputStream
	request.Partial = true
	request.completeSegments = map[string]bool{}
	request.startsMidWord = map[string]bool{}
	return &Stream{engine: engine, request: request, window: window, lookbehind: width, texts: map[string]string{}}, nil
}

// Delta is new assistant text for one streamed field.
type Delta struct {
	ID    string
	Text  string
	Group string
}

// PushSegments keeps independent candidates and text fields in separate
// inspection buffers while retaining their shared native frame ordering.
// Completed prefixes identify candidates whose final boundary is now known.
func (s *Stream) PushSegments(ctx context.Context, frame []byte, segments []Delta, completed ...string) ([][]byte, error) {
	if err := ValidateSegments(assistantText(segments)); err != nil {
		return nil, err
	}
	if (s.engine == nil || !s.engine.HasPhase(guardrail.OutputStream)) && s.masks == nil {
		return [][]byte{frame}, nil
	}
	// Inspect across the retained suffix before releasing any part of a new
	// frame. Native framing and escaped JSON count toward the memory bound.
	if len(frame) > s.window || s.bytes+len(frame) > s.window {
		return nil, ErrSurface
	}
	lengths := make(map[string]int, len(segments))
	for _, segment := range segments {
		if segment.Group != "" && segment.Text != "" {
			s.activate(segment.Group, segment.ID)
		}
		if s.request.completeSegments[segment.ID] && segment.Text != "" {
			return nil, ErrSurface
		}
		if _, exists := s.texts[segment.ID]; !exists {
			if len(s.ids) >= MaxSegments {
				return nil, ErrSurface
			}
			s.ids = append(s.ids, segment.ID)
		}
		s.texts[segment.ID] += segment.Text
		lengths[segment.ID] = len(segment.Text)
	}
	for _, prefix := range completed {
		s.completePrefix(prefix)
	}
	s.frames = append(s.frames, heldFrame{slices.Clone(frame), lengths})
	s.bytes += len(frame)
	if err := s.inspect(ctx); err != nil {
		return nil, err
	}
	if len(completed) > 0 {
		s.dropPermanentSent()
	}
	release := s.releaseAmounts()
	var out [][]byte
	released := 0
	for released < len(s.frames) {
		first := s.frames[released]
		ready := true
		for id, n := range first.textBytes {
			if n > 0 && release[id] < n {
				ready = false
				break
			}
		}
		if !ready {
			break
		}
		out = append(out, first.frame)
		for id, n := range first.textBytes {
			release[id] -= n
			if n > 0 {
				s.releaseText(id, n)
			}
		}
		s.bytes -= len(first.frame)
		s.frames[released] = heldFrame{}
		released++
	}
	if released > 0 {
		remaining := copy(s.frames, s.frames[released:])
		clear(s.frames[remaining:])
		s.frames = s.frames[:remaining]
	}
	return out, nil
}
func assistantText(deltas []Delta) []Segment {
	segments := make([]Segment, len(deltas))
	for i, d := range deltas {
		segments[i] = Segment{ID: d.ID, Role: Assistant, Text: d.Text}
	}
	return segments
}

func (s *Stream) inspect(ctx context.Context) error {
	request := s.request
	segments := make([]Segment, len(s.ids))
	for i, id := range s.ids {
		segments[i] = Segment{ID: id, Role: Assistant, Text: s.masks.Restore(s.texts[id])}
	}
	request.Segments = segments
	result, err := s.engine.Evaluate(ctx, request, nil)
	s.pendingWords = result.pendingWords
	s.decisions = guardrail.MergeEvidence(s.decisions, result.Decisions)
	var changed map[string]string
	for _, segment := range result.Segments {
		if segment.Text == s.texts[segment.ID] {
			continue
		}
		oldPrefix := s.texts[segment.ID][:s.sent[segment.ID]]
		mutable, ok := strings.CutPrefix(segment.Text, oldPrefix)
		if !ok {
			return ErrSurface
		}
		if changed == nil {
			changed = make(map[string]string)
		}
		changed[segment.ID] = mutable
	}
	if len(changed) > 0 {
		if s.rewrite == nil {
			return ErrSurface
		}
		remaining := make(map[string]string, len(changed))
		for id, text := range changed {
			remaining[id] = text
		}
		total := 0
		for i := range s.frames {
			fields := map[string]string{}
			for id, text := range remaining {
				if s.frames[i].textBytes[id] > 0 {
					fields[id] = text
					s.frames[i].textBytes[id] = len(text)
					remaining[id] = ""
				}
			}
			if len(fields) > 0 {
				frame, err := s.rewrite(s.frames[i].frame, fields)
				if err != nil {
					return err
				}
				s.frames[i].frame = frame
			}
			total += len(s.frames[i].frame)
		}
		for _, sent := range s.sent {
			total += sent
		}
		if total > s.window {
			return ErrSurface
		}
		s.bytes = total
		for id, text := range changed {
			s.texts[id] = s.texts[id][:s.sent[id]] + text
		}
	}
	return err
}
func (s *Stream) Finish(ctx context.Context) ([][]byte, error) {
	s.request.Partial = false
	if err := s.inspect(ctx); err != nil {
		return nil, err
	}
	out := make([][]byte, len(s.frames))
	for i, f := range s.frames {
		out[i] = f.frame
	}
	s.frames = nil
	s.texts = map[string]string{}
	s.ids = nil
	s.active = nil
	s.paused = nil
	s.sent = nil
	s.pendingWords = nil
	s.bytes = 0
	return out, nil
}
func (s *Stream) Decisions() []guardrail.Evidence { return slices.Clone(s.decisions) }
