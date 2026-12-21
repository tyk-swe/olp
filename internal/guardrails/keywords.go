package guardrails

import (
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"golang.org/x/text/cases"
)

type keywordConfig struct {
	Words       []string `json:"words"`
	Substrings  bool     `json:"substrings,omitempty"`
	Replacement string   `json:"replacement,omitempty"`
}
type keywordNode struct {
	ascii   [256]int32
	next    map[rune]int
	fail    int
	lengths []int
}
type keywordDetector struct {
	nodes    []keywordNode
	config   keywordConfig
	maxWidth int
	maxRunes int
}

func (k *keywordDetector) width() int { return k.maxWidth }
func compileKeywords(raw json.RawMessage) (*keywordDetector, error) {
	var config keywordConfig
	if err := DecodeConfig(raw, &config); err != nil {
		return nil, err
	}
	if len(config.Words) < 1 || len(config.Words) > 1000 || len(config.Replacement) > 512 {
		return nil, errors.New("invalid keyword configuration")
	}
	if config.Replacement == "" {
		config.Replacement = "[REDACTED]"
	}
	k := &keywordDetector{config: config, nodes: []keywordNode{{next: map[rune]int{}}}}
	total := 0
	for _, word := range config.Words {
		total += len(word)
		if word == "" || len(word) > 512 || total > 16<<10 || !utf8.ValidString(word) {
			return nil, errors.New("invalid keyword list")
		}
		runes := []rune(cases.Fold().String(word))
		state := 0
		k.maxWidth = max(k.maxWidth, len(runes)*utf8.UTFMax+2*utf8.UTFMax)
		k.maxRunes = max(k.maxRunes, len(runes))
		for _, r := range runes {
			next, ok := k.nodes[state].next[r]
			if !ok {
				next = len(k.nodes)
				k.nodes = append(k.nodes, keywordNode{next: map[rune]int{}})
				k.nodes[state].next[r] = next
				if r >= 0 && r < utf8.RuneSelf {
					k.nodes[state].ascii[r] = int32(next)
				}
			}
			state = next
		}
		k.nodes[state].lengths = append(k.nodes[state].lengths, len(runes))
	}
	queue := make([]int, 0, len(k.nodes[0].next))
	for _, next := range k.nodes[0].next {
		queue = append(queue, next)
	}
	for len(queue) > 0 {
		state := queue[0]
		queue = queue[1:]
		k.nodes[state].ascii = k.nodes[k.nodes[state].fail].ascii
		for r, next := range k.nodes[state].next {
			if r >= 0 && r < utf8.RuneSelf {
				k.nodes[state].ascii[r] = int32(next)
			}
			queue = append(queue, next)
			f := k.nodes[state].fail
			for f != 0 && k.nodes[f].next[r] == 0 {
				f = k.nodes[f].fail
			}
			k.nodes[next].fail = k.nodes[f].next[r]
			k.nodes[next].lengths = append(k.nodes[next].lengths, k.nodes[k.nodes[next].fail].lengths...)
		}
	}
	for i := range k.nodes {
		for b := byte('A'); b <= 'Z'; b++ {
			k.nodes[i].ascii[b] = k.nodes[i].ascii[b+'a'-'A']
		}
		for b := utf8.RuneSelf; b < 256; b++ {
			k.nodes[i].ascii[b] = -1
		}
	}
	return k, nil
}
func (k *keywordDetector) emitMatches(e Evaluation, s Segment, starts []int, state, position, end int, wholeEnd bool, redactions []Redaction) ([]Redaction, bool, error) {
	pending := false
	for _, length := range k.nodes[state].lengths {
		start := starts[(position-length+1)%len(starts)]
		if !k.config.Substrings {
			if !wholeEnd || position >= length && starts[(position-length)%len(starts)] == start {
				continue
			}
			before, _ := utf8.DecodeLastRuneInString(s.Text[:start])
			after, _ := utf8.DecodeRuneInString(s.Text[end:])
			if wordRune(before) || wordRune(after) || start == 0 && e.startsMidWord[s.ID] {
				continue
			}
			if e.Partial && !e.completeSegments[s.ID] && end == len(s.Text) {
				pending = true
				continue
			}
		}
		redactions = append(redactions, Redaction{s.ID, start, end, k.config.Replacement})
		if len(redactions) > MaxFindings {
			return nil, false, ErrEvaluation
		}
	}
	return redactions, pending, nil
}

type keywordCursor struct {
	starts     []int
	state      int
	position   int
	pos        int
	redactions []Redaction
	pending    []string
	fold       cases.Caser
	foldReady  bool
	source     [utf8.UTFMax]byte
	folded     [32]byte
}

func (c *keywordCursor) advancePos() {
	c.position++
	c.pos++
	if c.pos == len(c.starts) {
		c.pos = 0
	}
}

func (k *keywordDetector) detect(ctx context.Context, e Evaluation) (Verdict, error) {
	// Retain only the source starts a match can reference. Pure-ASCII segments
	// avoid the starts ring buffer entirely; Unicode segments allocate it lazily.
	var cursor keywordCursor
	for _, s := range e.Segments {
		if err := k.detectSegment(ctx, e, s, &cursor); err != nil {
			return Verdict{}, err
		}
	}
	verdict := redacting(MergeRedactions(cursor.redactions), "keyword.match")
	verdict.pendingWords = cursor.pending
	return verdict, nil
}

func (k *keywordDetector) ensureStarts(c *keywordCursor) {
	if len(c.starts) > 0 {
		return
	}
	c.starts = make([]int, k.maxRunes+1)
}

func (k *keywordDetector) emitASCIIMatches(e Evaluation, s Segment, state, end int, c *keywordCursor) error {
	pending := false
	for _, length := range k.nodes[state].lengths {
		start := end - length
		if !k.config.Substrings {
			before := utf8.RuneError
			if start > 0 {
				before = rune(s.Text[start-1])
			}
			after, _ := utf8.DecodeRuneInString(s.Text[end:])
			if wordRune(before) || wordRune(after) || start == 0 && e.startsMidWord[s.ID] {
				continue
			}
			if e.Partial && !e.completeSegments[s.ID] && end == len(s.Text) {
				pending = true
				continue
			}
		}
		c.redactions = append(c.redactions, Redaction{s.ID, start, end, k.config.Replacement})
		if len(c.redactions) > MaxFindings {
			return ErrEvaluation
		}
	}
	if pending {
		c.pending = append(c.pending, s.ID)
	}
	return nil
}

func (k *keywordDetector) detectSegment(ctx context.Context, e Evaluation, s Segment, c *keywordCursor) error {
	nodes := k.nodes
	rootASCII := &nodes[0].ascii
	text := s.Text
	n := len(text)
	state := 0
	offset := 0
	for offset < n {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunkEnd := min(n, offset+4096)
		for offset < chunkEnd {
			if state == 0 {
				for offset < chunkEnd {
					next := rootASCII[text[offset]]
					if next == 0 {
						offset++
						continue
					}
					if next < 0 {
						return k.transitionUnicode(ctx, e, s, c, 0, offset)
					}
					state = int(next)
					if len(nodes[state].lengths) > 0 {
						if err := k.emitASCIIMatches(e, s, state, offset+1, c); err != nil {
							return err
						}
					}
					offset++
					break
				}
				continue
			}
			next := nodes[state].ascii[text[offset]]
			if next < 0 {
				return k.transitionUnicode(ctx, e, s, c, state, offset)
			}
			state = int(next)
			if len(nodes[state].lengths) > 0 {
				if err := k.emitASCIIMatches(e, s, state, offset+1, c); err != nil {
					return err
				}
			}
			offset++
		}
	}
	return nil
}

func (k *keywordDetector) transitionUnicode(ctx context.Context, e Evaluation, s Segment, c *keywordCursor, state, offset int) error {
	k.ensureStarts(c)
	c.state = state
	c.position = offset
	ring := len(c.starts)
	c.pos = offset % ring
	back := min(offset, ring)
	for j := offset - back; j < offset; j++ {
		c.starts[j%ring] = j
	}
	return k.detectSegmentUnicode(ctx, e, s, c, offset)
}

func (k *keywordDetector) detectSegmentUnicode(ctx context.Context, e Evaluation, s Segment, c *keywordCursor, offset int) error {
	lastCheck := offset
	text := s.Text
	for offset < len(text) {
		if offset-lastCheck >= 1024 {
			lastCheck = offset
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		b := text[offset]
		if b < utf8.RuneSelf {
			if err := k.stepASCII(e, s, c, offset, b); err != nil {
				return err
			}
			offset++
			continue
		}
		width, err := k.stepUnicode(e, s, c, offset)
		if err != nil {
			return err
		}
		offset += width
	}
	return nil
}

func (k *keywordDetector) stepASCII(e Evaluation, s Segment, c *keywordCursor, offset int, b byte) error {
	c.starts[c.pos] = offset
	c.state = int(k.nodes[c.state].ascii[b])
	if len(k.nodes[c.state].lengths) > 0 {
		redactions, ambiguous, err := k.emitMatches(e, s, c.starts, c.state, c.position, offset+1, true, c.redactions)
		if err != nil {
			return err
		}
		c.redactions = redactions
		if ambiguous {
			c.pending = append(c.pending, s.ID)
		}
	}
	c.advancePos()
	return nil
}

func (k *keywordDetector) stepUnicode(e Evaluation, s Segment, c *keywordCursor, offset int) (int, error) {
	r, width := utf8.DecodeRuneInString(s.Text[offset:])
	if !c.foldReady {
		c.fold = cases.Fold()
		c.foldReady = true
	}
	n := utf8.EncodeRune(c.source[:], r)
	c.fold.Reset()
	size, read, err := c.fold.Transform(c.folded[:], c.source[:n], true)
	if err != nil || read != n {
		return 0, ErrEvaluation
	}
	for i := 0; i < size; {
		foldedRune, foldedWidth := utf8.DecodeRune(c.folded[i:size])
		c.starts[c.pos] = offset
		if foldedRune >= 0 && foldedRune < utf8.RuneSelf {
			c.state = int(k.nodes[c.state].ascii[foldedRune])
		} else {
			for c.state != 0 && k.nodes[c.state].next[foldedRune] == 0 {
				c.state = k.nodes[c.state].fail
			}
			c.state = k.nodes[c.state].next[foldedRune]
		}
		if len(k.nodes[c.state].lengths) > 0 {
			redactions, ambiguous, err := k.emitMatches(e, s, c.starts, c.state, c.position, offset+width, i+foldedWidth == size, c.redactions)
			if err != nil {
				return 0, err
			}
			c.redactions = redactions
			if ambiguous {
				c.pending = append(c.pending, s.ID)
			}
		}
		c.advancePos()
		i += foldedWidth
	}
	return width, nil
}
