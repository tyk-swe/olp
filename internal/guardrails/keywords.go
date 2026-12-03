package guardrails

import (
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"golang.org/x/text/cases"
)

type KeywordConfig struct {
	Words       []string `json:"words"`
	Substrings  bool     `json:"substrings,omitempty"`
	Replacement string   `json:"replacement,omitempty"`
}
type keywordNode struct {
	ascii   [utf8.RuneSelf]int32
	next    map[rune]int
	fail    int
	lengths []int
}
type keywordDetector struct {
	nodes    []keywordNode
	config   KeywordConfig
	maxWidth int
	maxRunes int
}

func (k *keywordDetector) width() int { return k.maxWidth }
func compileKeywords(raw json.RawMessage) (*keywordDetector, error) {
	var config KeywordConfig
	if err := decodeConfig(raw, &config); err != nil {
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
			if wordRune(before) || wordRune(after) {
				continue
			}
			if e.Partial && !e.completeSegments[s.ID] && end == len(s.Text) {
				pending = true
				continue
			}
		}
		redactions = append(redactions, Redaction{s.ID, start, end, k.config.Replacement})
		if len(redactions) > MaxFindings {
			return nil, false, errEvaluation
		}
	}
	return redactions, pending, nil
}
func (k *keywordDetector) detect(ctx context.Context, e Evaluation) (Verdict, error) {
	var redactions []Redaction
	var pending []string
	// Retain only the source starts a match can reference. ASCII folding does
	// no allocation; full Unicode folding uses reusable stack buffers.
	var startsBuf [64]int
	var starts []int
	if need := k.maxRunes + 1; need <= len(startsBuf) {
		starts = startsBuf[:need]
	} else {
		starts = make([]int, need)
	}
	startsLen := len(starts)
	nodes := k.nodes
	var fold cases.Caser
	var foldReady bool
	var source [utf8.UTFMax]byte
	var folded [32]byte
	for _, s := range e.Segments {
		state, position, pos := 0, 0, 0
		lastCheck := -1024
		text := s.Text
		for offset := 0; offset < len(text); {
			if offset-lastCheck >= 1024 {
				lastCheck = offset
				if err := ctx.Err(); err != nil {
					return Verdict{}, err
				}
			}
			b := text[offset]
			if b < utf8.RuneSelf {
				starts[pos] = offset
				state = int(nodes[state].ascii[b])
				if len(nodes[state].lengths) > 0 {
					var err error
					var ambiguous bool
					redactions, ambiguous, err = k.emitMatches(e, s, starts, state, position, offset+1, true, redactions)
					if err != nil {
						return Verdict{}, err
					}
					if ambiguous {
						pending = append(pending, s.ID)
					}
				}
				position++
				pos++
				if pos == startsLen {
					pos = 0
				}
				offset++
				continue
			}
			r, width := utf8.DecodeRuneInString(text[offset:])
			if !foldReady {
				fold = cases.Fold()
				foldReady = true
			}
			n := utf8.EncodeRune(source[:], r)
			fold.Reset()
			size, read, err := fold.Transform(folded[:], source[:n], true)
			if err != nil || read != n {
				return Verdict{}, errEvaluation
			}
			for i := 0; i < size; {
				foldedRune, foldedWidth := utf8.DecodeRune(folded[i:size])
				starts[pos] = offset
				if foldedRune >= 0 && foldedRune < utf8.RuneSelf {
					state = int(nodes[state].ascii[foldedRune])
				} else {
					for state != 0 && nodes[state].next[foldedRune] == 0 {
						state = nodes[state].fail
					}
					state = nodes[state].next[foldedRune]
				}
				if len(nodes[state].lengths) > 0 {
					var ambiguous bool
					redactions, ambiguous, err = k.emitMatches(e, s, starts, state, position, offset+width, i+foldedWidth == size, redactions)
					if err != nil {
						return Verdict{}, err
					}
					if ambiguous {
						pending = append(pending, s.ID)
					}
				}
				position++
				pos++
				if pos == startsLen {
					pos = 0
				}
				i += foldedWidth
			}
			offset += width
		}
	}
	verdict := Redacting(mergeRedactions(redactions), "keyword.match")
	verdict.pendingWords = pending
	return verdict, nil
}
