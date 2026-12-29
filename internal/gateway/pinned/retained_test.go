package pinned

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func TestRetainedFidelityChanges(t *testing.T) {
	t.Parallel()
	strict := routing.RouteFidelity{Mode: routing.FidelityStrict}
	transformed := routing.RouteFidelity{Mode: routing.FidelityTransformed}
	for _, tc := range []struct {
		kind       string
		old, live  routing.RouteFidelity
		read, work bool
	}{
		{resources.KindStrictResponse, strict, transformed, false, false},
		{resources.KindResponse, transformed, strict, true, false},
		{resources.KindInteraction, strict, transformed, false, false},
		{resources.KindInteraction, transformed, strict, true, false},
		{resources.KindInteraction, strict, strict, true, true},
	} {
		for use, allowed := range map[RetainedUse]bool{RetainedHousekeeping: true, RetainedRetrieval: tc.read, RetainedNewWork: tc.work} {
			e := retainedResourceContract(&resources.Resource{Kind: tc.kind}, tc.old, tc.live, use)
			if (e == nil) != allowed || e != nil && e.Status != 409 {
				t.Fatal(tc, use, e)
			}
		}
	}
}

func TestRetainedWorkIntersectsLiveAuthority(t *testing.T) {
	t.Parallel()
	historical := resources.ResolvedPin{
		Invocation: invoke.Target{
			Provider: routing.Provider{ID: "p", RevisionID: "original", Limits: &routing.Limits{TokensPerMinute: new(int64(70))}},
			Slot:     routing.Slot{ID: "s", Enabled: true, Limits: routing.Limits{RequestsPerMinute: new(int64(5))}},
		},
		Route: routing.Route{
			ID:             "r",
			Slug:           "route",
			OverallTimeout: 1000,
			MaxAttempts:    2,
			Behavior: routing.Behavior{
				CallerCostExempt: true,
				Budget:           &routing.CostLimits{DailyCostLimit: new("10"), MonthlyCostLimit: new("20")},
			},
		},
		Target: routing.Target{ProviderID: "p", ProviderModel: "model", Timeout: 800},
	}
	live := (&routing.Snapshot{
		Providers: map[string]routing.Provider{
			"p": {
				ID:         "p",
				RevisionID: "new",
				Enabled:    true,
				Limits:     &routing.Limits{TokensPerMinute: new(int64(80)), MaxConcurrency: new(int64(2))},
				Slots: []routing.Slot{
					{
						ID:             "s",
						Enabled:        true,
						AllowedAPIKeys: []string{"key"},
						Limits:         routing.Limits{RequestsPerMinute: new(int64(3))},
					},
				},
			},
		},
		Routes: map[string]routing.Route{
			"route": {
				ID:             "r",
				Slug:           "route",
				Operations:     []string{"generation"},
				OverallTimeout: 900,
				MaxAttempts:    4,
				Behavior:       routing.Behavior{Budget: &routing.CostLimits{DailyCostLimit: new("9"), MonthlyCostLimit: new("30")}},
				Targets:        []routing.Target{{ProviderID: "p", ProviderModel: "model", Timeout: 500}},
			},
		},
	}).ReadOnly()
	got, e := restrictRetainedWork(live, "key", historical, "generation")
	if e != nil {
		t.Fatal(e)
	}
	p, r := got.Invocation.Provider, got.Route
	if p.RevisionID != "original" ||
		*p.Limits.TokensPerMinute != 70 ||
		*p.Limits.MaxConcurrency != 2 ||
		*got.Invocation.Slot.RequestsPerMinute != 3 ||
		got.Target.Timeout != 500 ||
		r.CallerCostExempt ||
		r.OverallTimeout != 900 ||
		r.MaxAttempts != 2 ||
		*r.Budget.DailyCostLimit != "9" ||
		*r.Budget.MonthlyCostLimit != "20" {
		t.Fatalf("retained work %+v", got)
	}
	if _, e := restrictRetainedWork(live, "other", historical, "generation"); e == nil || e.Status != 409 {
		t.Fatal(e)
	}
	if _, e := restrictRetainedWork(live, "key", historical, "embeddings"); e == nil || e.Status != 409 {
		t.Fatal(e)
	}
}

func TestPageUpgradesFreeReadsBeforePaidWork(t *testing.T) {
	t.Parallel()
	key := authority.Authority{ID: uuid.NewString(), Policy: authority.KeyPolicy{DailyCostLimit: new("2")}}
	adm := &quota.Admission{CostAccountingReady: func(context.Context) error { return errors.New("incomplete") }}
	page := NewPage(adm, key, "openai", uuid.NewString())
	if _, e := page.Reserve(t.Context(), false, 0, time.Minute); e != nil {
		t.Fatal(e)
	}
	join := func(*admission.Lease) { t.Fatal("joined an unapproved reservation") }
	if e := page.AdmitRoute(t.Context(), "route", AdmissionPlan{Free: true}, false, time.Minute, join); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e := page.AdmitRoute(t.Context(), "route", AdmissionPlan{}, false, time.Minute, join); e == nil || e.Code != "cost_accounting_incomplete" {
			t.Fatal(e)
		}
	}
}

func TestBatchSettlementPinsLinePricing(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0).UTC()
	provider, revision := uuid.NewString(), uuid.NewString()
	price := rates.RoutingPrice{
		RevisionID: revision,
		Price:      rates.Price{ProviderKind: "openai_compatible", Model: "model", Operation: "generation", PerRequest: new("1")},
	}
	account := BatchAccount{
		Binding: &Binding{Provider: routing.Provider{ID: provider}, Model: "model"},
		Envelope: events.Envelope{
			AccountingID:        uuid.NewString(),
			KeyID:               uuid.NewString(),
			RuntimeGenerationID: uuid.NewString(),
			StartedAt:           now,
			CompletedAt:         now,
			Route:               "route",
			Status:              200,
		},
		Fact: events.AttemptFact{
			ProviderID:         provider,
			ProviderRevisionID: uuid.NewString(),
			UpstreamModel:      "model",
			StartedAt:          now,
			UsageObserved:      true,
			UsageComplete:      true,
		},
		Inputs: signals.New(signals.Data{RefreshedAt: now, Prices: []rates.RoutingPrice{price}}),
	}
	account.Binding.Provider.Kind = "openai_compatible"
	account.Binding.Provider.ProfileID = connectors.BedrockBatchProfile
	event, err := account.SettlementTemplate("openai", "generation")
	if err != nil {
		t.Fatal(err)
	}
	if !event.Committed || event.UsageComplete || event.Operation != "generation" || len(event.Attempts) != 1 {
		t.Fatalf("template %+v", event)
	}
	attempt := event.Attempts[0]
	if !attempt.Usage.Evidence.Uncertain() ||
		attempt.Usage.Evidence.Observed() ||
		attempt.Routing.PricingRevisionID == nil ||
		*attempt.Routing.PricingRevisionID != revision {
		t.Fatalf("usage %+v routing %+v", attempt.Usage, attempt.Routing)
	}
	var flags map[string]json.RawMessage
	if err := json.Unmarshal(*attempt.Routing.Policy, &flags); err != nil || string(flags["batch_aggregate_pricing_uncertain"]) != "true" {
		t.Fatal(flags, err)
	}
	var policy events.AttemptPolicy
	if err := json.Unmarshal(*attempt.Routing.Policy, &policy); err != nil || !policy.PricingPinned || !policy.RateCardPinned {
		t.Fatal(policy, err)
	}
	account.Inputs = signals.New(signals.Data{RefreshedAt: now.Add(-signals.PerformanceMaxAge - time.Second)})
	if event, err := account.SettlementTemplate("openai", "generation"); err == nil || event != nil {
		t.Fatal(event, err)
	}
}

func TestDurableExpiryUsesEarlierDeadline(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	service := &Service{now: func() time.Time { return now }}
	early, late := now.Add(time.Second), now.Add(2*resources.DurableLifetime)
	local := service.DurableExpiry(nil)
	if !local.Equal(now.Add(resources.DurableLifetime-time.Second)) || !service.DurableExpiry(&late).Equal(*local) || !service.DurableExpiry(&early).Equal(early) {
		t.Fatal(local)
	}
}

func TestRetainedWildcardBatchRequiresSameLiveModel(t *testing.T) {
	t.Parallel()
	slot := routing.Slot{ID: "slot", Enabled: true, AllowedModels: []string{"gpt-a"}}
	historical := resources.ResolvedPin{
		Invocation:  invoke.Target{Provider: routing.Provider{ID: "provider"}, Slot: slot, Model: "gpt-a"},
		Route:       routing.Route{ID: "route", Slug: "team/*"},
		Target:      routing.Target{ProviderID: "provider", ProviderModel: "gpt-a"},
		PublicModel: "team/a",
	}
	for _, tc := range []struct {
		name, pattern, enabled, allowed string
		shadowed, want                  bool
	}{
		{"match", "gpt-*", "gpt-a", "gpt-a", false, true},
		{"different mapping", "other-*", "gpt-a", "gpt-a", false, false},
		{"disabled model", "gpt-*", "gpt-b", "gpt-a", false, false},
		{"slot restriction", "gpt-*", "gpt-a", "gpt-b", false, false},
		{"exact route takes precedence", "gpt-*", "gpt-a", "gpt-a", true, false},
	} {
		current := &routing.Snapshot{
			Providers: map[string]routing.Provider{"provider": {
				ID: "provider", Enabled: true, Capabilities: []routing.Capability{{Model: tc.enabled, Operation: "batch", Surface: "openai", Mode: "unary"}},
				Slots: []routing.Slot{{ID: "slot", Enabled: true, AllowedModels: []string{tc.allowed}}},
			}},
			Routes: map[string]routing.Route{"team/*": {
				ID: "route", Slug: "team/*", Operations: []string{"batch"},
				Targets: []routing.Target{{ProviderID: "provider", ProviderModel: tc.pattern}},
			}},
		}
		if tc.shadowed {
			current.Routes["team/a"] = routing.Route{ID: "another", Slug: "team/a"}
		}
		_, err := restrictRetainedWork(current.ReadOnly(), "key", historical, "batch")
		if (err == nil) != tc.want {
			t.Errorf("%s returned %v", tc.name, err)
		}
	}
}

func TestRetainedPublicError(t *testing.T) {
	t.Parallel()
	param := "secret_field"

	t.Run("credential 401 and 403 keep mapped 502 status and code", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			rawStatus int
			code      string
		}{
			{http.StatusUnauthorized, "upstream_authentication_failed"},
			{http.StatusForbidden, "upstream_permission_denied"},
		} {
			in := &fault.Error{
				Status:     http.StatusBadGateway,
				Type:       "server_error",
				Code:       tc.code,
				Message:    "The upstream provider rejected the configured credential.",
				Param:      &param,
				RetryAfter: 3 * time.Second,
				NoRetry:    true,
			}
			got := RetainedPublicError(in, tc.rawStatus)
			if got.Status != http.StatusBadGateway || got.Code != tc.code || got.Param != nil || got.RetryAfter != 3*time.Second || !got.NoRetry {
				t.Fatalf("RetainedPublicError(%d) = %+v", tc.rawStatus, got)
			}
		}
	})

	t.Run("non-credential fault never restores raw 401 or 403", func(t *testing.T) {
		t.Parallel()
		for _, rawStatus := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			got := RetainedPublicError(fault.ServerError(http.StatusBadGateway, "upstream_rejected", "nope"), rawStatus)
			if got.Status != http.StatusBadGateway || got.Code != "provider_resource_error" {
				t.Fatalf("RetainedPublicError(%d) = %+v, want 502 provider_resource_error", rawStatus, got)
			}
		}
	})

	t.Run("preserves RetryAfter, NoRetry, timeout 504, and rate-limit 429", func(t *testing.T) {
		t.Parallel()
		rateLimited := RetainedPublicError(&fault.Error{
			Status:     http.StatusTooManyRequests,
			Type:       "rate_limit_error",
			Code:       "upstream_rate_limit",
			RetryAfter: 7 * time.Second,
		}, http.StatusTooManyRequests)
		if rateLimited.Status != http.StatusTooManyRequests || rateLimited.RetryAfter != 7*time.Second || rateLimited.Code != "provider_resource_error" {
			t.Fatalf("rateLimited = %+v", rateLimited)
		}

		unavailable := RetainedPublicError(&fault.Error{
			Status:     http.StatusBadGateway,
			Type:       "server_error",
			Code:       "upstream_unavailable",
			RetryAfter: 4 * time.Second,
			NoRetry:    true,
		}, http.StatusServiceUnavailable)
		if unavailable.Status != http.StatusServiceUnavailable || unavailable.RetryAfter != 4*time.Second || !unavailable.NoRetry {
			t.Fatalf("unavailable = %+v", unavailable)
		}

		timeout := RetainedPublicError(fault.ServerError(http.StatusGatewayTimeout, "gateway_timeout", "timed out"), 0)
		if timeout.Status != http.StatusGatewayTimeout || timeout.Code != "provider_resource_error" {
			t.Fatalf("timeout = %+v", timeout)
		}

		nilErr := RetainedPublicError(nil, http.StatusUnauthorized)
		if nilErr.Status != http.StatusBadGateway || nilErr.Code != "provider_resource_error" {
			t.Fatalf("nilErr = %+v", nilErr)
		}
	})
}
