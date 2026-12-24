package guardrails

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
)

// Stream holds original frames until no finite-width detector can match text
// spanning them. Successful strict frames are emitted byte-for-byte. The
// adapter supplies text deltas from its native inspection contract.
type Stream struct {
	engine        *Engine
	streamEntries []compiledEntry
	evalDecisions []guardrail.Evidence
	deadlineCtx   syncDeadlineContext
	request       Evaluation
	window        int
	lookbehind    int
	bytes         int
	texts         map[string][]byte
	ids           []string
	evalSegments  []Segment
	frames        []heldFrame
	decisions     guardrail.EvidenceAccumulator
	rewrite       func([]byte, map[string]string) ([]byte, error)
	masks         *Masking
	active        map[string]string
	paused        map[string]bool
	sent          map[string]int
	pendingWords  map[string]bool
}
type heldFrame struct {
	frame       []byte
	singleID    string
	singleBytes int
	textBytes   map[string]int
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
	var streamEntries []compiledEntry
	if engine != nil {
		for r := range engine.all {
			if r.entry.Phase == guardrail.OutputStream {
				streamEntries = append(streamEntries, r)
				width = max(width, r.detector.width()+utf8.UTFMax)
			}
		}
	}
	request.Phase = guardrail.OutputStream
	request.Partial = true
	request.completeSegments = map[string]bool{}
	request.startsMidWord = map[string]bool{}
	var evalDecisions []guardrail.Evidence
	if len(streamEntries) > 0 {
		evalDecisions = make([]guardrail.Evidence, 0, len(streamEntries))
	}
	return &Stream{
		engine:        engine,
		streamEntries: streamEntries,
		evalDecisions: evalDecisions,
		request:       request,
		window:        window,
		lookbehind:    width,
		texts:         map[string][]byte{},
	}, nil
}

// Delta is new assistant text for one streamed field.
type Delta struct {
	ID    string
	Text  string
	Group string
}

func validateDeltas(deltas []Delta) error {
	if len(deltas) > MaxSegments {
		return ErrSurface
	}
	var seen map[string]bool
	if len(deltas) > 8 {
		seen = make(map[string]bool, len(deltas))
	}
	total := 0
	for i, d := range deltas {
		total += len(d.Text)
		if !guardrail.ValidIdentifier(d.ID) || !utf8.ValidString(d.Text) || total > MaxContentBytes {
			return ErrSurface
		}
		if seen != nil {
			if seen[d.ID] {
				return ErrSurface
			}
			seen[d.ID] = true
		} else {
			for j := range i {
				if deltas[j].ID == d.ID {
					return ErrSurface
				}
			}
		}
	}
	return nil
}

func bytesViewString(b []byte) string {
	return unsafe.String(unsafe.SliceData(b), len(b))
}

// PushSegments keeps independent candidates and text fields in separate
// inspection buffers while retaining their shared native frame ordering.
// Completed prefixes identify candidates whose final boundary is now known.
func (s *Stream) PushSegments(ctx context.Context, frame []byte, segments []Delta, completed ...string) ([][]byte, error) {
	if err := validateDeltas(segments); err != nil {
		return nil, err
	}
	if len(s.streamEntries) == 0 && s.masks == nil {
		return [][]byte{frame}, nil
	}
	// Inspect across the retained suffix before releasing any part of a new
	// frame. Native framing and escaped JSON count toward the memory bound.
	if len(frame) > s.window || s.bytes+len(frame) > s.window {
		return nil, ErrSurface
	}
	held := heldFrame{frame: slices.Clone(frame)}
	if len(segments) > 1 {
		held.textBytes = make(map[string]int, len(segments))
	}
	for _, segment := range segments {
		if segment.Group != "" && segment.Text != "" {
			s.activate(segment.Group, segment.ID)
		}
		if s.request.completeSegments[segment.ID] && segment.Text != "" {
			return nil, ErrSurface
		}
		buf, exists := s.texts[segment.ID]
		if !exists {
			if len(s.ids) >= MaxSegments {
				return nil, ErrSurface
			}
			s.ids = append(s.ids, segment.ID)
		}
		s.texts[segment.ID] = append(buf, segment.Text...)
		if len(segments) == 1 {
			held.singleID = segment.ID
			held.singleBytes = len(segment.Text)
		} else {
			held.textBytes[segment.ID] = len(segment.Text)
		}
	}
	for _, prefix := range completed {
		s.completePrefix(prefix)
	}
	s.frames = append(s.frames, held)
	s.bytes += len(frame)
	if err := s.inspect(ctx); err != nil {
		return nil, err
	}
	if len(completed) > 0 {
		s.dropPermanentSent()
	}
	var out [][]byte
	released := 0
	if len(s.ids) == 1 {
		onlyID := s.ids[0]
		avail := s.releaseAmount(onlyID)
		for released < len(s.frames) {
			first := s.frames[released]
			n := first.singleBytes
			if first.textBytes != nil {
				n = first.textBytes[onlyID]
			}
			if n > 0 && avail < n {
				break
			}
			out = append(out, first.frame)
			avail -= n
			if n > 0 {
				s.releaseText(onlyID, n)
			}
			s.bytes -= len(first.frame)
			s.frames[released] = heldFrame{}
			released++
		}
	} else {
		release := s.releaseAmounts()
		for released < len(s.frames) {
			first := s.frames[released]
			ready := true
			if first.textBytes == nil {
				if first.singleBytes > 0 && release[first.singleID] < first.singleBytes {
					ready = false
				}
			} else {
				for id, n := range first.textBytes {
					if n > 0 && release[id] < n {
						ready = false
						break
					}
				}
			}
			if !ready {
				break
			}
			out = append(out, first.frame)
			if first.textBytes == nil {
				if first.singleBytes > 0 {
					release[first.singleID] -= first.singleBytes
					s.releaseText(first.singleID, first.singleBytes)
				}
			} else {
				for id, n := range first.textBytes {
					release[id] -= n
					if n > 0 {
						s.releaseText(id, n)
					}
				}
			}
			s.bytes -= len(first.frame)
			s.frames[released] = heldFrame{}
			released++
		}
	}
	if released > 0 {
		remaining := copy(s.frames, s.frames[released:])
		clear(s.frames[remaining:])
		s.frames = s.frames[:remaining]
	}
	return out, nil
}

func (s *Stream) inspect(ctx context.Context) error {
	request := s.request
	if cap(s.evalSegments) < len(s.ids) {
		s.evalSegments = make([]Segment, len(s.ids))
	} else {
		s.evalSegments = s.evalSegments[:len(s.ids)]
	}
	total := 0
	for i, id := range s.ids {
		text := bytesViewString(s.texts[id])
		if s.masks != nil {
			text = s.masks.Restore(text)
		}
		total += len(text)
		s.evalSegments[i] = Segment{ID: id, Role: Assistant, Text: text}
	}
	request.Segments = s.evalSegments
	request.validated = s.masks == nil && total <= MaxContentBytes
	result, err := s.engine.evaluateEntries(ctx, s.streamEntries, request, nil, s.evalDecisions, &s.deadlineCtx)
	s.deadlineCtx = syncDeadlineContext{}
	s.pendingWords = result.pendingWords
	s.decisions.AddAll(result.Decisions)
	clear(result.Decisions)
	s.evalDecisions = result.Decisions[:0]
	var changed map[string]string
	for _, segment := range result.Segments {
		current := bytesViewString(s.texts[segment.ID])
		if segment.Text == current {
			continue
		}
		oldPrefix := current[:s.sent[segment.ID]]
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
				if s.frames[i].textBytes == nil {
					if s.frames[i].singleID == id && s.frames[i].singleBytes > 0 {
						fields[id] = text
						s.frames[i].singleBytes = len(text)
						remaining[id] = ""
					}
				} else if s.frames[i].textBytes[id] > 0 {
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
			s.texts[id] = append(s.texts[id][:s.sent[id]], text...)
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
	s.texts = map[string][]byte{}
	s.ids = nil
	s.active = nil
	s.paused = nil
	s.sent = nil
	s.pendingWords = nil
	s.bytes = 0
	return out, nil
}
func (s *Stream) Decisions() []guardrail.Evidence { return s.decisions.Decisions() }
