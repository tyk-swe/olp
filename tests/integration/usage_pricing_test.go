//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	priceadmin "github.com/tyk-swe/olp/internal/usage/pricebook/admin"
	"github.com/tyk-swe/olp/tests/harness"
	"github.com/tyk-swe/olp/tests/harness/vendor"
)

func TestUsagePersistsPinnedRateCardsAtLaterObservation(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	if _, err := pool.Exec(t.Context(), `UPDATE olp.api_keys SET project_id=NULL WHERE id=$1`, fixture.keyID); err != nil {
		t.Fatal(err)
	}
	agent, group := uuid.NewString(), uuid.NewString()
	fixture.addKey(t, agent)
	mustExec(t, pool, `INSERT INTO olp.budget_groups(id,name,project_id,etag,created_by,daily_cost_limit)
		VALUES($1,'rate card',$2,$1,$3,100)`, group, fixture.projectID, fixture.ownerID)
	providerRevision := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by)
		VALUES($1,$2,1,'Rate card fixture','{}','[]','[]',$1,$3)`, providerRevision, fixture.providerID, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	card, oldRevision, newRevision := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.rate_cards(id,project_id,created_by) VALUES($1,$2,$3)`, card, fixture.projectID, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.rate_card_revisions(id,rate_card_id,revision,markup,effective_at,created_by)
		VALUES($1,$2,1,2,$3,$4),($5,$2,2,3,$6,$4)`, oldRevision, card, fixture.observedAt.Add(-time.Minute), fixture.ownerID, newRevision, fixture.observedAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, policy, revision, charge string
	}{
		{"old_pin", fmt.Sprintf(`{"rate_card_pinned":true,"rate_card_revision_id":%q}`, oldRevision), oldRevision, "0.0004"},
		{"pinned_absence", `{"rate_card_pinned":true,"rate_card_revision_id":null}`, "", "0.0002"},
		{"stale_unpinned", `{"rate_card_pinned":false,"rate_card_revision_id":null}`, newRevision, "0.0006"},
	} {
		t.Run(test.name, func(t *testing.T) {
			attempt := fixture.attempt(1)
			input, output := int64(100), int64(50)
			attempt.Usage.InputTokens, attempt.Usage.OutputTokens = &input, &output
			policy := json.RawMessage(test.policy)
			attempt.Routing = &usage.Routing{ProviderRevisionID: providerRevision, Policy: &policy}
			event := fixture.event(attempt)
			event.AgentPrincipalID = agent
			event.DelegationPairDigest = strings.Repeat("a", 64)
			event.EndUserDigest = strings.Repeat("b", 64)
			event.BudgetGroupID = &group
			event.RequestCompletedAt = fixture.observedAt.Add(2 * time.Second)
			event.Attempts[0].CompletedAt = event.RequestCompletedAt
			event.ObservedAt = event.RequestCompletedAt
			accepted, err := usage.NewAccountingEvent(event)
			if err != nil {
				t.Fatal(err)
			}
			result, err := ingest.PersistEvent(t.Context(), pool, accepted)
			if err != nil || result.Outcome != ingest.PersistOutcomePersisted {
				t.Fatalf("persist rate-card pin: outcome=%v error=%v", result.Outcome, err)
			}
			if replay, err := ingest.PersistEvent(t.Context(), pool, accepted); err != nil || replay.Outcome != ingest.PersistOutcomeDuplicate {
				t.Fatalf("rate-card redelivery outcome=%v error=%v", replay.Outcome, err)
			}
			var balanced bool
			err = pool.QueryRow(t.Context(), `WITH balances AS (
				SELECT accrued,charged FROM olp.api_key_cost_windows WHERE api_key_id IN ($1,$2) AND window_kind='day'
				UNION ALL SELECT accrued,charged FROM olp.budget_group_cost_windows WHERE budget_group_id=$3 AND window_kind='day'
				UNION ALL SELECT accrued,charged FROM olp.end_user_cost_windows WHERE account_id=$4 AND window_kind='day'
			), facts AS (
				SELECT sum(estimated_cost) AS cost,sum(charge) AS charge FROM olp.attempt_usage_facts WHERE api_key_id=$1
			) SELECT count(*)=4 AND bool_and(accrued=cost AND charged=charge) FROM balances CROSS JOIN facts`,
				fixture.keyID, agent, group, limits.EndUserKeyID(fixture.keyID, event.EndUserDigest)).Scan(&balanced)
			if err != nil || !balanced {
				t.Fatalf("key, agent, group or end-user balance differs from persisted facts after redelivery: %v", err)
			}
			var revision string
			var costMatches, chargeMatches bool
			if err := pool.QueryRow(t.Context(), `SELECT COALESCE(rate_card_revision_id::text,''),estimated_cost=0.0002,charge=$2::numeric
				FROM olp.attempt_usage_facts WHERE attempt_id=$1`, attempt.ID, test.charge).Scan(&revision, &costMatches, &chargeMatches); err != nil {
				t.Fatal(err)
			}
			if revision != test.revision || !costMatches || !chargeMatches {
				t.Fatalf("persisted revision=%q cost matches=%t charge matches=%t; want revision=%q charge=%s", revision, costMatches, chargeMatches, test.revision, test.charge)
			}
		})
	}
}

func TestPricingSourceEditDuringRefreshDiscardsTheOldResponse(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, _ := identityOwner(t, pool)
	started, resume := make(chan struct{}, 1), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			started <- struct{}{}
			<-resume
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"currency":"USD","prices":[{"provider_kind":"openai_compatible","model":%q,"operation":"generation","currency":"USD","per_request":"1"}]}`, vendor.Model)
	}))
	defer upstream.Close()
	defer close(resume)
	client := managementHTTPAs(t, pool, owner, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
		(&priceadmin.API{Access: server, Egress: policy}).Register(mux)
	})
	body := fmt.Sprintf(`{"name":"rates","url":"%s/old"}`, upstream.URL)
	source := expectStatus(t, "create pricing source", client.call(t, "POST", "/api/v1/pricing/sources", "", body), http.StatusCreated)
	refresh := source.location + "/refresh"
	pending := asyncWrite(t.Context(), client, "POST", refresh, "", "")
	select {
	case <-started:
	case result := <-pending:
		t.Fatalf("refresh finished before fetching: %d %s", result.status, result.body)
	}
	edit := fmt.Sprintf(`{"url":"%s/new"}`, upstream.URL)
	expectStatus(t, "edit during fetch", client.call(t, "PATCH", source.location, source.etag, edit), http.StatusOK)
	resume <- struct{}{}
	expectStatus(t, "stale refresh", <-pending, http.StatusPreconditionFailed)
	var count int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM olp.pricing_source_snapshots").Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale pricing snapshots = %d, error %v", count, err)
	}
	expectStatus(t, "refresh current source", client.call(t, "POST", refresh, "", ""), http.StatusOK)
}
