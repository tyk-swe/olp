package kernel

import (
	"context"
	"slices"
	"sync"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/guardrails"
)

type guardrailCall struct {
	engine   *guardrails.Engine
	ctx      context.Context
	masks    *guardrails.Masking
	input    []guardrails.Segment
	metadata bool
	models   map[[32]byte]guardrails.Verdict
	ledger   guardrailLedger
}

func (g *guardrailCall) record(values []guardrail.Evidence) { g.ledger.record(values) }

func (g *guardrailCall) evidence() []guardrail.Evidence { return g.ledger.request() }

type guardrailLedger struct {
	mu            sync.Mutex
	all           []guardrail.Evidence
	attemptActive bool
	attempt       []guardrail.Evidence
}

func (l *guardrailLedger) record(values []guardrail.Evidence) {
	if len(values) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = guardrail.MergeEvidence(l.all, values)
	if l.attemptActive {
		l.attempt = guardrail.MergeEvidence(l.attempt, values)
	}
}

func (l *guardrailLedger) request() []guardrail.Evidence {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.all)
}

func (l *guardrailLedger) startAttempt(input []guardrail.Evidence) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attemptActive = true
	l.attempt = slices.Clone(input)
}

func (l *guardrailLedger) finishAttempt() []guardrail.Evidence {
	l.mu.Lock()
	defer l.mu.Unlock()
	decisions := l.attempt
	l.attemptActive = false
	l.attempt = nil
	return decisions
}

func (l *guardrailLedger) duringAttempt() ([]guardrail.Evidence, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.attempt), l.attemptActive
}
