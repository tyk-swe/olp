package estimate

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"sync"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type Count struct {
	Tokens     int64
	Provenance Provenance
}

type Prompt struct {
	request       *wire.Request
	generation    bool
	in            input
	tally         *tally
	retainedInput int64
}

func (p *Prompt) WithRetainedInputTokens(tokens int64) *Prompt {
	copy := *p
	copy.retainedInput = min(max(tokens, 0), MaxTokens)
	return &copy
}

func (p *Prompt) retainedCount(count Count, context int64) (Count, int64) {
	count.Tokens = addBounded(count.Tokens, p.retainedInput)
	return count, addBounded(context, p.retainedInput)
}

type tally struct {
	mu      sync.Mutex
	counted []counted
	observe func(Family)
}

type counted struct {
	counter Counter
	count   Count
	context int64
	detail  *Breakdown
}

func Walk(request *wire.Request) *Prompt {
	return walk(request, nil)
}

func WalkWithBreakdown(request *wire.Request) *Prompt {
	return walk(request, &inputBreakdown{})
}

func walk(request *wire.Request, breakdown *inputBreakdown) *Prompt {
	p := &Prompt{request: request, generation: request == nil || request.Family.Operation() == wire.OperationGeneration, tally: &tally{}, in: input{breakdown: breakdown}}
	if request != nil {
		walkInput(&p.in, request.Family, requestFields(request))
	}
	return p
}

func (p *Prompt) Request() *wire.Request { return p.request }

func (p *Prompt) Observe(fn func(Family)) *Prompt {
	p.tally.mu.Lock()
	p.tally.observe = fn
	p.tally.mu.Unlock()
	return p
}

func (p *Prompt) Follow(source *Prompt) {
	if p.request != nil && source.request != nil && (p.request.Family == wire.Completions || source.request.Family == wire.Completions) && !bytes.Equal(p.request.Field("prompt"), source.request.Field("prompt")) {
		return
	}
	if p != source && p.in.equal(&source.in) {
		p.tally = source.tally
	}
}

func (p *Prompt) Input(c Counter) Count {
	count, _, _ := p.input(c)
	return count
}

func (p *Prompt) input(c Counter) (Count, int64, *Breakdown) {
	t := p.tally
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, entry := range t.counted {
		if entry.counter == c {
			count, context := p.retainedCount(entry.count, entry.context)
			return count, context, entry.detail
		}
	}
	var count Count
	var context int64
	var detail *Breakdown
	batch := false
	if p.request != nil && p.request.Family == wire.Completions {
		prompt, _ := p.request.OIF().Document().Root().Lookup("prompt")
		items := prompt.Elements()
		if len(items) > 0 && (items[0].Kind() == oif.String || items[0].Kind() == oif.Array) {
			batch = true
			budget := ExactBytes
			for _, item := range items {
				var single input
				if p.in.breakdown != nil {
					single.breakdown = &inputBreakdown{}
				}
				walker{in: &single, category: conversation}.embedding(valueNode(item))
				part, components := c.countWithBudget(&single, false, &budget)
				if part.Tokens > context || detail == nil {
					detail = components
				}
				context = max(context, part.Tokens)
				count.Tokens = addBounded(count.Tokens, part.Tokens)
				if count.Provenance == "" {
					count.Provenance = part.Provenance
				} else {
					count.Provenance = Weaker(count.Provenance, part.Provenance)
				}
			}
		}
	}
	if !batch {
		count, detail = c.countWithBudget(&p.in, false, nil)
		context = count.Tokens
	}
	t.counted = append(t.counted, counted{c, count, context, detail})
	if t.observe != nil {
		t.observe(c.Family())
	}
	total, withRetained := p.retainedCount(count, context)
	return total, withRetained, detail
}

type Estimate struct {
	Input        int64
	ContextInput int64
	Breakdown    *Breakdown
	Output       *int64
	Candidates   int64
	Provenance   Provenance
	Family       Family

	generation  bool
	inputCopies int64
}

type Bounds struct {
	Reserve    int64
	Input      int64
	Reply      int64
	Provenance Provenance
}

func (e Estimate) Bounds() Bounds {
	return Bounds{Reserve: e.Tokens(), Input: e.InputExposure(), Reply: e.Reply(), Provenance: e.Provenance}
}

func PreparedBounds(request *wire.Request, source, prepared Estimate) Bounds {
	original := source
	if request != nil && request.Family == wire.Completions && original.Output == nil {
		original.Output = prepared.Output
	}
	before, after := original.Bounds(), prepared.Bounds()
	return Bounds{
		Reserve:    max(before.Reserve, after.Reserve),
		Input:      max(before.Input, after.Input),
		Reply:      max(before.Reply, after.Reply),
		Provenance: Weaker(before.Provenance, after.Provenance),
	}
}

func (e Estimate) Tokens() int64 {
	if !e.generation {
		return max(e.Input, 1)
	}
	return max(addBounded(e.InputExposure(), e.Reply()), 1)
}

func (e Estimate) InputExposure() int64 {
	return multiplyBounded(e.Input, max(e.inputCopies, 1))
}

func (e Estimate) Reply() int64 {
	if !e.generation {
		return 0
	}
	return ReplyTokens(e.Output, e.Candidates)
}

func ReplyTokens(output *int64, candidates int64) int64 {
	bound := int64(DefaultOutputTokens)
	if output != nil {
		bound = *output
	}
	return multiplyBounded(max(bound, 1), max(candidates, 1))
}

func (p *Prompt) Estimate(c Counter, defaults map[string]json.RawMessage) Estimate {
	count, context, detail := p.input(c)
	e := Estimate{Input: count.Tokens, ContextInput: context, Provenance: count.Provenance, Family: c.Family(), Candidates: 1, generation: p.generation}
	if extra, ok := p.defaulted(defaults); ok {
		more := c.count(&extra, p.in.messages > 0)
		e.Input = addBounded(e.Input, more.Tokens)
		e.ContextInput = addBounded(e.ContextInput, more.Tokens)
		e.Provenance = Weaker(e.Provenance, more.Provenance)
	}
	if !p.generation {
		e.Input = max(e.Input, 1)
		e.ContextInput = max(e.ContextInput, 1)
	}
	if detail != nil {
		e.Breakdown = detail.withRemainder(e.ContextInput)
	}
	return e.withOutput(p.request, defaults)
}

func FixedInput(request *wire.Request, input int64) Estimate {
	e := Estimate{Input: input, ContextInput: input, Candidates: 1, generation: request.Family.Operation() == wire.OperationGeneration}
	return e.withOutput(request, nil)
}

func (e Estimate) withOutput(request *wire.Request, defaults map[string]json.RawMessage) Estimate {
	if !e.generation {
		return e
	}
	resolved := e
	resolved.Output, resolved.Candidates = OutputBounds(request, defaults)
	if request != nil && request.Family == wire.Completions {
		copies := int64(1)
		for _, name := range []string{"n", "best_of"} {
			if n, ok := integerValue(fieldOf(request, defaults, name)); ok {
				copies = max(copies, n)
			}
		}
		resolved.inputCopies = copies
	}
	return resolved
}

func (p *Prompt) defaulted(defaults map[string]json.RawMessage) (in input, ok bool) {
	if p.request == nil || !slices.ContainsFunc(promptFields, func(name string) bool { return mayHoldPrompt(name, defaults[name]) }) {
		return input{}, false
	}
	walkInput(&in, p.request.Family, func(name string) node {
		fallback := defaults[name]
		if !mayHoldPrompt(name, fallback) {
			return node{}
		}
		own := p.request.Field(name)
		if name == "generationConfig" {
			return rawNode(unsetMembers(own, fallback))
		}
		if len(own) > 0 {
			return node{}
		}
		return rawNode(fallback)
	})
	return in, !in.empty()
}

func mayHoldPrompt(name string, raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	members, partial := promptMembers[name]
	if !partial || bytes.Contains(raw, []byte(`\u`)) {
		return true
	}
	return slices.ContainsFunc(members, func(member string) bool { return bytes.Contains(raw, []byte(member)) })
}

func unsetMembers(own, fallback json.RawMessage) json.RawMessage {
	if len(own) == 0 {
		return fallback
	}
	sent := jsonObject(own)
	if sent == nil {
		return nil
	}
	unset := jsonObject(fallback)
	maps.DeleteFunc(unset, func(name string, _ json.RawMessage) bool { _, ok := sent[name]; return ok })
	if len(unset) == 0 {
		return nil
	}
	merged, _ := json.Marshal(unset)
	return merged
}

func Weaker(a, b Provenance) Provenance {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func rank(p Provenance) int {
	switch p {
	case ProvenanceTokenizer:
		return 0
	case ProvenanceCalibrated:
		return 1
	}
	return 2
}

func (c Counter) count(in *input, primed bool) Count {
	count, _ := c.countWithBudget(in, primed, nil)
	return count
}

func (c Counter) countWithBudget(in *input, primed bool, budget *int) (Count, *Breakdown) {
	m := c.Meter()
	if budget != nil {
		m.budget = min(m.budget, *budget)
		if m.budget == 0 {
			m.encoding = nil
		}
		defer func() { *budget = m.budget }()
	}
	if m.encoding == nil {
		tokens, provenance := c.scale(in.heuristic)
		total := addBounded(tokens, in.flat)
		if in.breakdown != nil {
			return Count{total, provenance}, (meteredBreakdown{}).finish(m, *in.breakdown, in.heuristic, tokens, total)
		}
		return Count{total, provenance}, nil
	}
	parts := meterInput(&m, in)
	tokens, provenance := m.Total()
	textTokens := tokens
	if m.encoding != nil {
		framing := c.Framing()
		if primed {
			framing.Reply = 0
		}
		tokens = addBounded(tokens, framing.Overhead(in.messages, in.names))
		if in.approx && provenance == ProvenanceTokenizer {
			provenance = ProvenanceCalibrated
		}
	}
	total := addBounded(tokens, in.flat)
	if in.breakdown != nil {
		return Count{total, provenance}, parts.finish(m, *in.breakdown, m.heuristic, textTokens, total)
	}
	return Count{total, provenance}, nil
}

func meterInput(m *Meter, in *input) meteredBreakdown {
	var parts meteredBreakdown
	for _, s := range in.text {
		if in.breakdown == nil {
			m.add(s.text, s.rest, s.heuristic)
		} else {
			parts.add(m, s, s.category)
		}
	}
	if m.encoding == nil {
		return parts
	}
	for _, role := range in.roles {
		if in.breakdown == nil {
			m.Add(role)
		} else {
			parts.add(m, segment{text: role, heuristic: -1}, unclassified)
		}
	}
	return parts
}
