package guardeval

import (
	"context"
	"slices"
	"sync"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/guardrails"
)

type State struct {
	Engine        *guardrails.Engine
	Context       context.Context
	masks         *guardrails.Masking
	Input         []guardrails.Segment
	precheck      *parallelPrecheck
	models        map[[32]byte]guardrails.Verdict
	mu            sync.Mutex
	all           []guardrail.Evidence
	attemptActive bool
	attempt       []guardrail.Evidence
	asyncCaptured bool
	asyncOverflow bool
	asyncSegments []guardrails.Segment
}

func (s *State) Masks() *guardrails.Masking {
	return s.masks
}

func (s *State) SetAsyncOutput(segments []guardrails.Segment, overflow bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asyncCaptured = true
	s.asyncOverflow = overflow
	s.asyncSegments = slices.Clone(segments)
}

func (s *State) AsyncOutput() (segments []guardrails.Segment, overflow, captured bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asyncSegments), s.asyncOverflow, s.asyncCaptured
}

func (s *State) Record(values []guardrail.Evidence) {
	if len(values) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all = guardrail.MergeEvidence(s.all, values)
	if s.attemptActive {
		s.attempt = guardrail.MergeEvidence(s.attempt, values)
	}
}

func (s *State) Evidence() []guardrail.Evidence {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.all)
}

func (s *State) StartAttempt(input []guardrail.Evidence) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attemptActive = true
	s.attempt = slices.Clone(input)
}

func (s *State) FinishAttempt() []guardrail.Evidence {
	s.mu.Lock()
	defer s.mu.Unlock()
	decisions := s.attempt
	s.attemptActive = false
	s.attempt = nil
	return decisions
}

func (s *State) DuringAttempt() ([]guardrail.Evidence, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.attempt), s.attemptActive
}
