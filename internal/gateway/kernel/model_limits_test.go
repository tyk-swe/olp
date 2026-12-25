package kernel

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

type modelStore struct {
	mu                sync.Mutex
	denyCost          bool
	ttlMillis         int64
	reserved, settled []string
}

func (s *modelStore) Do(_ context.Context, cmd ...string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cmd[0] == "EXISTS" {
		return int64(0), nil
	}
	if strings.HasSuffix(cmd[3], ":rate") {
		s.ttlMillis, _ = strconv.ParseInt(cmd[10], 10, 64)
		return []any{int64(2), int64(0), "rpm", int64(1000), int64(1), int64(0)}, nil
	}
	if cmd[2] == "2" {
		s.settled = append(s.settled, cmd[6])
		return []any{int64(1), int64(1), "ok", int64(1), int64(0)}, nil
	}
	if s.denyCost {
		return []any{int64(1), int64(0), "daily_cost", int64(500), int64(1), int64(0)}, nil
	}
	// The reservation amount is ARGV[3], after the EVAL header and keys.
	keyCount, err := strconv.Atoi(cmd[2])
	if err != nil {
		return nil, err
	}
	args := cmd[3+keyCount:]
	s.reserved = append(s.reserved, args[2])
	return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(0)}, nil
}

func (s *modelStore) Pipeline(ctx context.Context, cmds ...[]string) ([]any, error) {
	replies := make([]any, len(cmds))
	for i, cmd := range cmds {
		replies[i], _ = s.Do(ctx, cmd...)
	}
	return replies, nil
}

func TestModelQuotaFallback(t *testing.T) {
	for _, cost := range []bool{false, true} {
		condition := classRateLimit
		policy := authority.AdmissionLimits{RequestsPerMinute: new(int64(1))}
		if cost {
			condition = routing.FallbackBudget
			policy = authority.AdmissionLimits{DailyCostLimit: new("1")}
		}
		t.Run(condition, func(t *testing.T) {
			h := newHarness(t, Config{}, limitsWithClient(t, &modelStore{denyCost: cost}))
			key := h.rt.keys[fullKey]
			key.Policy.ModelLimits = authority.ModelLimits{modelA: policy}
			h.rt.keys[fullKey] = key
			h.republish(func(s *routing.Snapshot, _, b routing.Provider) {
				route := s.Routes[routeSlug]
				backup := route
				backup.ID, backup.RoutingID, backup.RevisionID = b.ID, b.ID, uuid.NewString()
				backup.Slug, backup.Targets = "backup", route.Targets[1:]
				s.Routes[backup.Slug] = backup
				route.Targets = route.Targets[:1]
				route.Fallbacks = []routing.Fallback{{Route: backup.Slug, On: []string{condition}}}
				s.Routes[routeSlug] = route
			})
			if got := enter(t, h, nil, entryChat); got.status != http.StatusOK || h.mock.count("a") != 0 || h.mock.count("b") != 1 {
				t.Fatalf("fallback reply=%+v calls=%d/%d", got, h.mock.count("a"), h.mock.count("b"))
			}
		})
	}
}

func TestWorkflowModelRateAdmission(t *testing.T) {
	store := &modelStore{}
	h := newHarness(t, Config{}, limitsWithClient(t, store))
	x := costExecution(t, entryChat, wire.Chat, 1, routing.Attempt{})
	x.Caller.authority = admissionAuthority(authority.KeyPolicy{ModelLimits: authority.ModelLimits{"model-a": {RequestsPerMinute: new(int64(1))}}})
	x.model.workflow = &workflow.Run{}
	attempt := x.Plan.Leg.attempts[0]
	provider := x.Snapshot().Provider(attempt.ProviderID)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	gate := h.gateway.Execute.gateAttempt(ctx, x, attempt, &provider, &provider.Slots[0], quota.CombinedDemand(1), time.Now().Add(time.Minute))
	if gate.verdict != gateRejected || gate.rejection.quota != quota.Model {
		t.Fatalf("workflow bypassed model quota: %+v", gate)
	}
	if store.ttlMillis <= 0 || store.ttlMillis > 5000 {
		t.Fatalf("model TTL ignored caller deadline: %dms", store.ttlMillis)
	}
}

func TestModelCostSettlementAcrossAttempts(t *testing.T) {
	store := &modelStore{}
	h := newHarness(t, Config{}, limitsWithClient(t, store))
	x := costExecution(t, entryChat, wire.Chat, 2, routing.Attempt{Price: costPrice()})
	x.Identity.id = uuid.NewString()
	x.Plan.Leg.Route.OverallTimeout = 5000
	x.Caller.authority = admissionAuthority(authority.KeyPolicy{ModelLimits: authority.ModelLimits{"model-a": {DailyCostLimit: new("5")}}})
	a := x.Plan.Leg.attempts[0]
	p := x.Snapshot().Provider(a.ProviderID)
	for range 2 {
		gate := h.gateway.Execute.gateAttempt(t.Context(), x, a, &p, &p.Slots[0], quota.CombinedDemand(10), time.Now().Add(time.Minute))
		if gate.verdict != gateAdmitted {
			t.Fatalf("gate = %+v", gate)
		}
		fact := events.AttemptFact{UpstreamModel: a.UpstreamModel, ProviderID: p.ID, Price: a.Price, Class: "success", StartedAt: time.Now()}
		fact.ObserveUsage(&wire.Usage{InputTokens: 10, TotalTokens: 10}, true)
		fact.RecordEvidence(false)
		if err, cancelled := gate.hold.complete(t.Context(), h.gateway.Execute, x, attemptCompletion{fact: fact, attempt: a}); err != nil || cancelled {
			t.Fatalf("completion failed: %v cancelled=%v", err, cancelled)
		}
	}
	h.gateway.Settle.SettleAdmission(t.Context(), x)
	if x.evidence().Cost("").IsZero() || len(store.reserved) != 2 || store.reserved[0] == store.reserved[1] || len(store.settled) != 1 || store.settled[0] != x.evidence().Cost("").String() {
		t.Fatalf("reservations=%v settlements=%v actual=%s", store.reserved, store.settled, x.evidence().Cost("").String())
	}
}

func TestModelTokenLimitRequiresAttemptEstimate(t *testing.T) {
	h := newHarness(t, Config{}, limitsWithClient(t, &modelStore{}))
	key := h.rt.keys[fullKey]
	key.Policy.ModelLimits = authority.ModelLimits{modelA: {TokensPerMinute: new(int64(1))}}
	h.rt.keys[fullKey] = key
	h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
		route := s.Routes[routeSlug]
		route.Targets = route.Targets[:1]
		s.Routes[routeSlug] = route
	})
	if got := enter(t, h, nil, entryChat); got.code != "request_exceeds_token_limit" || h.mock.count("a") != 0 {
		t.Fatalf("model token limit reply=%+v calls=%d", got, h.mock.count("a"))
	}
}

func TestModelCostsOnConcurrentCollectionEntries(t *testing.T) {
	store := &modelStore{}
	h := newHarness(t, Config{}, limitsWithClient(t, store))
	x := costExecution(t, entryChat, wire.Chat, 2, routing.Attempt{Price: costPrice()})
	x.Identity.id = uuid.NewString()
	x.Caller.authority = admissionAuthority(authority.KeyPolicy{ModelLimits: authority.ModelLimits{"model-a": {DailyCostLimit: new("5")}}})
	a := x.Plan.Leg.attempts[0]
	p := x.Snapshot().Provider(a.ProviderID)
	route := x.Plan.Leg.Route
	x.Plan.Leg.Route = nil
	x.model.generation.parsed = nil
	demand := quota.CombinedDemand(10)
	deadline := time.Now().Add(time.Minute)
	if gate := h.gateway.Execute.gateAttemptForRoute(t.Context(), x, a, nil, &p, &p.Slots[0], demand, deadline, false); gate.verdict != gateUnmeterable {
		t.Fatalf("missing route verdict=%v", gate.verdict)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			gate := h.gateway.Execute.gateAttemptForRoute(t.Context(), x, a, route, &p, &p.Slots[0], demand, deadline, false)
			if gate.verdict != gateAdmitted {
				t.Errorf("admission verdict=%v", gate.verdict)
				return
			}
			h.gateway.Settle.ReleaseHold(t.Context(), gate.hold)
		})
	}
	wg.Wait()
	h.gateway.Settle.SettleAdmission(t.Context(), x)
	if len(store.reserved) != 2 || len(store.settled) != 1 || store.settled[0] != "0" {
		t.Fatalf("reservations=%v settlements=%v", store.reserved, store.settled)
	}
}
