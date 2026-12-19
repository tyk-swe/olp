//go:build integration

package integration_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/harness"
)

const providerEndpoint = `{"kind":"openai_compatible","auth_mode":"api_key","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:9/v1"}`

func TestProviderSlotsShowActiveSharedQuota(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	configuration := func(assignment routing.SharedTokenQuota) []byte {
		cfg, err := connection.Decode([]byte(providerEndpoint))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Options.SharedTokenQuotas = []routing.SharedTokenQuota{assignment}
		return encoded(t, cfg)
	}
	active := routing.SharedTokenQuota{Model: "model-a", Group: "shared", TokensPerMinute: 1000}
	revision := uuid.NewString()
	exec(`INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by)
		VALUES($1,$2,1,'quota-fixture',$3,'[]','[]',$1,$4)`, revision, f.providerID, configuration(active), f.ownerID)
	exec(`UPDATE olp.providers SET state='active',active_revision=1,active_revision_id=$2 WHERE id=$1`, f.providerID, revision)

	awayFromMinuteRollover()
	runner := newRunner(t)
	const used int64 = 700
	lookup := limits.SharedQuotaLookup(routing.SharedTokenQuotaGroupID(f.projectID, active.Group))
	if _, err := runner.ReserveRate(ctx, scripts.RateReservation{Lookup: lookup, LeaseID: uuid.NewString(), Tokens: used, TokensPerMinute: active.TokensPerMinute, TTL: time.Minute, Stated: true}); err != nil {
		t.Fatal(err)
	}
	client := managementHTTPAs(t, pool, f.ownerID, func(mux *http.ServeMux, api *access.Server, security managementSecurity) {
		providers.New(providers.Deps{Access: api, Secrets: security.store, Egress: &egress.Policy{}, Getenv: func(string) string { return "" }, Quotas: fleet.New(runner), Log: slog.New(slog.DiscardHandler)}).Register(mux)
	})
	type usage struct {
		Used    int64 `json:"tokens_this_minute"`
		Ceiling int64 `json:"tokens_per_minute"`
	}
	for _, draftGroup := range []string{active.Group, "renamed"} {
		draft := routing.SharedTokenQuota{Model: active.Model, Group: draftGroup, TokensPerMinute: 2000}
		exec(`UPDATE olp.providers SET configuration=$2 WHERE id=$1`, f.providerID, configuration(draft))
		res := client.call(t, http.MethodGet, "/api/v1/providers/"+f.providerID+"/credential-slots", "", "")
		var body struct {
			Groups map[string]usage `json:"shared_group_usage"`
		}
		if res.status != 200 || json.Unmarshal(res.body, &body) != nil {
			t.Fatalf("credential slots returned HTTP %d %s", res.status, res.body)
		}
		if got := body.Groups[active.Group]; len(body.Groups) != 1 || got != (usage{Used: used, Ceiling: active.TokensPerMinute}) {
			t.Fatalf("credential slots with draft group %q returned %+v, want active group %q with %d used of %d", draftGroup, body.Groups, active.Group, used, active.TokensPerMinute)
		}
		t.Logf("GET credential-slots with draft group %q: HTTP %d shared_group_usage=%+v", draftGroup, res.status, body.Groups)
	}
}

func TestProviderProbeKeepsNewerEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		changeETag bool
		status     int
	}{{"another probe completed", false, http.StatusOK}, {"provider changed", true, http.StatusPreconditionFailed}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newProviderAPITestEnv(t, nil)
			id := uuid.NewString()
			etag := uuid.NewString()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, err := env.pool.Exec(r.Context(), `UPDATE olp.providers SET etag=CASE WHEN $2 THEN gen_random_uuid() ELSE etag END,
       last_probe_at=clock_timestamp(),last_probe_status='succeeded',last_probe_detail='Newer probe' WHERE id=$1`, id, tc.changeETag)
				if err != nil {
					t.Error(err)
				}
				w.WriteHeader(http.StatusUnauthorized)
			}))
			t.Cleanup(upstream.Close)
			cfg := `{"kind":"openai_compatible","auth_mode":"none","profile_id":"compatible-chat","profile_revision":"1","endpoint":` + strconv.Quote(upstream.URL+"/v1") + `}`
			mustExec(t, env.pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by) VALUES($1,'probed','openai_compatible','draft',$2,$3,$3,$4)`, id, cfg, etag, env.ownerID)
			mustExec(t, env.pool, `INSERT INTO olp.provider_slots(id,provider_id,is_default,position,name,enabled,priority,weight,restrictions,limits) VALUES($1,$2,true,0,'default',true,0,1,'{}','{}')`, uuid.NewString(), id)
			result := env.call(t, http.MethodPost, "/api/v1/providers/"+id+"/probe", "", etag, "")
			expectStatus(t, tc.name, result, tc.status)
			var detail string
			if err := env.pool.QueryRow(t.Context(), "SELECT last_probe_detail FROM olp.providers WHERE id=$1", id).Scan(&detail); err != nil {
				t.Fatal(err)
			}
			if detail != "Newer probe" {
				t.Fatalf("last probe detail = %q", detail)
			}
		})
	}
}
