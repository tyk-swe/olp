package respcache

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/cache"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type Service struct {
	backend      *cache.Store
	fingerprints atomic.Pointer[snapshotFingerprintCache]
}

func New(backend *cache.Store) *Service {
	return &Service{backend: backend}
}

type Request struct {
	Route     *routing.Route
	Named     *routing.Route
	Snapshot  *routing.View
	Attempts  []routing.Attempt
	Authority authority.Authority
	Guards    *guardrails.Engine
	Project   string
	KeyID     string
	Origin    usage.Origin

	Document      oif.Document
	Parsed        *wire.Request
	Family        wire.Format
	Dialect       oif.Identity
	Headers       http.Header
	Query         url.Values
	Operation     string
	Surface       string
	ClientSurface string
	Mode          string
	LimitRoute    string
	Directives    string
	Skip          bool
	Stateful      bool
	Unary         bool

	Now           func() time.Time
	AccountingID  func() string
	Prepare       func(*routing.Provider, routing.Attempt) (oif.Document, *fault.Error)
	CheckParallel func(context.Context) (*ParallelInput, error)
	Embed         func(context.Context, *routing.Route, authority.Authority, []byte) ([]byte, events.AttemptFact, error)
	RateCard      func(string, time.Time) *rates.RoutingCardRevision
	Committed     func(string, time.Time) bool
}

type ParallelInput struct {
	Engine *guardrails.Engine
	Input  []guardrails.Segment
}

type Observation struct {
	Result       string
	LookupReason usage.CacheLookupReason
	StoredBytes  int
	BackendIssue bool
}

func (c *State) Observe() Observation {
	return Observation{c.result, c.lookupReason, c.storedBytes, c.backendIssue}
}

func (c *State) Bypassed() bool { return c == nil || c.result == "bypass" }

func (c *State) CountsTokens() bool {
	return slices.Contains(c.policy.CountHitsAgainst, "tokens")
}

func (c *State) Spend() (string, string) { return c.budgetCost, c.budgetCharge }

func (c *State) CheckedParallel(engine *guardrails.Engine, input []guardrails.Segment) bool {
	return c != nil && c.parallelEngine == engine && slices.Equal(c.parallelInput, input)
}

func (c *State) SetBody(body []byte) {
	if c != nil && !c.Hit() {
		c.body = body
	}
}

func (c *State) Completion() *wire.Completion {
	return &wire.Completion{Body: c.entry.Body, Usage: c.metadata.Usage}
}

func (c *State) Replay(ctx context.Context, emit func([]byte) error) (bool, error) {
	for _, frame := range c.entry.Frames {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := emit(frame); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (c *State) HitFact(attempt routing.Attempt, mode string, now time.Time) events.AttemptFact {
	currency := ""
	if attempt.Price != nil {
		currency = attempt.Price.Currency
	}
	evidence := &usage.CacheEvidence{Result: c.result, AgeSeconds: c.age, Similarity: c.similarity, AvoidedCost: c.budgetCost, Currency: currency}
	if slices.Contains(c.policy.CountHitsAgainst, "budgets") {
		evidence.BudgetCost = c.budgetCost
		evidence.BudgetCharge = c.budgetCharge
	}
	return events.AttemptFact{Cache: evidence, Class: events.ClassCacheHit, Status: 200, StartedAt: now, ProviderID: attempt.ProviderID, ProviderRevisionID: attempt.ProviderRevisionID, TargetID: attempt.TargetID, UpstreamModel: attempt.UpstreamModel, Usage: c.metadata.Usage, UsageObserved: c.metadata.Usage != nil, UsageComplete: c.metadata.UsageComplete, Mode: mode}
}

func (c *State) NoteEmbeddingDispatch(dispatched bool) {
	c.embeddingDispatched = c.embeddingDispatched || dispatched
}

func (c *State) RateLease() *admission.Lease {
	if c == nil {
		return nil
	}
	return c.rateLease
}

func (c *State) Release(dispatched bool) (settled, refunded *admission.Lease) {
	lease := c.RateLease()
	if lease == nil {
		return nil, nil
	}
	if dispatched || c.Hit() || c.embeddingDispatched {
		return lease, nil
	}
	return nil, lease
}
