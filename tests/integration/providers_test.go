//go:build integration

package integration_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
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

type providerFixture struct {
	pool   *pgxpool.Pool
	drafts *providers.Drafts
	owner  string
}

type storedProvider struct {
	providerFixture
	id   string
	name string
	slot string
}

func TestProviderDraftChangesInvalidateStaleEvidence(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := providerFixture{pool: pool, owner: uuid.NewString(),
		drafts: providers.New(providers.Deps{Egress: &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}, Getenv: func(string) string { return "" }}).Drafts()}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.users (id,email,display_name,role,etag) VALUES ($1::uuid,$1::text || '@example.com','Provider fixture','owner',$1::uuid)`, f.owner); err != nil {
		t.Fatal(err)
	}
	t.Run("transport change", func(t *testing.T) {
		t.Parallel()
		p := f.certifiedDraft(t)
		pending := p.enroll(t, false)
		etag := p.etag(t)
		if err := p.store(t, p.name, `{"kind":"openai_compatible","auth_mode":"api_key","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:9/v1","options":{"operation_defaults":{"generation":{"dialect":"openai-chat","values":{"temperature":0.2}}}}}`); err != nil {
			t.Fatal(err)
		}
		p.wantEvidence(t, "declared")
		if !p.enrolled(t, pending) {
			t.Fatal("a transport change inside the credential boundary cancelled a pending enrollment")
		}
		if p.etag(t) == etag {
			t.Fatal("changed configuration kept its etag")
		}
	})
	t.Run("credential boundary change", func(t *testing.T) {
		t.Parallel()
		p := f.certifiedDraft(t)
		pending, continued := p.enroll(t, false), p.enroll(t, true)
		if err := p.store(t, p.name, `{"kind":"openai_compatible","auth_mode":"api_key","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:10/v1"}`); err != nil {
			t.Fatal(err)
		}
		p.wantEvidence(t, "declared")
		if p.enrolled(t, pending) {
			t.Fatal("a pending enrollment or its secret survived a credential boundary change")
		}
		if !p.enrolled(t, continued) {
			t.Fatal("a credential boundary change discarded an enrollment that had already continued")
		}
	})
	t.Run("credential boundary change with a stored credential", func(t *testing.T) {
		t.Parallel()
		p := f.certifiedDraft(t)
		if _, err := p.pool.Exec(t.Context(), `INSERT INTO olp.provider_credentials(id,provider_id,version) VALUES($1,$2,1)`, uuid.NewString(), p.id); err != nil {
			t.Fatal(err)
		}
		if err := p.store(t, p.name, `{"kind":"openai_compatible","auth_mode":"api_key","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:10/v1"}`); err != nil {
			t.Fatalf("moving a stored credential to another endpoint = %v, want nil", err)
		}
	})
	t.Run("restaged inventory", func(t *testing.T) {
		t.Parallel()
		p := f.certifiedDraft(t)
		extra := p
		extra.slot = uuid.NewString()
		p.stage(t, p.defaultSlot(), providers.DraftSlot{ID: extra.slot, Position: 1, Name: "extra", Enabled: true, Weight: 1})
		removed, kept := extra.enroll(t, false), p.enroll(t, false)
		p.stage(t, p.defaultSlot())
		if p.enrolled(t, removed) {
			t.Fatal("restaging without a slot kept its pending enrollment")
		}
		if !p.enrolled(t, kept) {
			t.Fatal("restaging without one slot cancelled another slot's pending enrollment")
		}
	})
	t.Run("unchanged configuration", func(t *testing.T) {
		t.Parallel()
		p := f.certifiedDraft(t)
		pending := p.enroll(t, false)
		etag := p.etag(t)
		if err := p.store(t, p.name, providerEndpoint); err != nil {
			t.Fatal(err)
		}
		if p.etag(t) != etag {
			t.Fatal("writing an unchanged configuration advanced the provider etag")
		}
		if err := p.store(t, p.name+"-renamed", providerEndpoint); err != nil {
			t.Fatal(err)
		}
		if p.etag(t) == etag {
			t.Fatal("renaming the provider kept its etag")
		}
		p.wantEvidence(t, "certified")
		if !p.enrolled(t, pending) {
			t.Fatal("renaming the provider cancelled a pending enrollment")
		}
	})
}

func (f providerFixture) certifiedDraft(t *testing.T) storedProvider {
	t.Helper()
	p := storedProvider{providerFixture: f, name: "provider-" + uuid.NewString(), slot: uuid.NewString()}
	if err := p.transact(t, func(tx pgx.Tx) error {
		prepared, err := f.drafts.Prepare(t.Context(), tx, providerConfiguration(t, providerEndpoint))
		if err != nil {
			return err
		}
		created, err := f.drafts.Create(t.Context(), tx, providers.Draft{Name: p.name, Configuration: prepared, CreatedBy: f.owner})
		if err != nil {
			return err
		}
		p.id = created.ID
		if err := f.drafts.StageInventory(t.Context(), tx, p.id, fixtureModels, []providers.DraftSlot{p.defaultSlot()}); err != nil {
			return err
		}
		_, err = tx.Exec(t.Context(), `UPDATE olp.provider_models SET capabilities=(SELECT jsonb_agg(c || jsonb_build_object('source','certified','certified_at',now(),'credential_fingerprint','fixture','tool_calls',true))
			FROM jsonb_array_elements(capabilities) c) WHERE provider_id=$1`, p.id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p.wantEvidence(t, "certified")
	return p
}

var fixtureModels = []providers.DraftModel{{UpstreamModel: "fixture-model", Enabled: true, Capabilities: []connection.Capability{
	{Operation: "generation", Surface: "openai", Mode: "unary"}, {Operation: "generation", Surface: "openai", Mode: "streaming"}}}}

func (p storedProvider) defaultSlot() providers.DraftSlot {
	return providers.DraftSlot{ID: p.slot, Default: true, Name: "default", Enabled: true, Weight: 1}
}

func (p storedProvider) stage(t *testing.T, slots ...providers.DraftSlot) {
	t.Helper()
	if err := p.transact(t, func(tx pgx.Tx) error {
		return p.drafts.StageInventory(t.Context(), tx, p.id, fixtureModels, slots)
	}); err != nil {
		t.Fatal(err)
	}
}

func providerConfiguration(t *testing.T, raw string) connection.Configuration {
	t.Helper()
	var configuration connection.Configuration
	if err := json.Unmarshal([]byte(raw), &configuration); err != nil {
		t.Fatal(err)
	}
	return configuration
}

func (p storedProvider) transact(t *testing.T, fn func(pgx.Tx) error) error {
	t.Helper()
	tx, err := p.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(t.Context())
}

func (p storedProvider) store(t *testing.T, name, configuration string) error {
	t.Helper()
	return p.transact(t, func(tx pgx.Tx) error {
		prepared, err := p.drafts.Prepare(t.Context(), tx, providerConfiguration(t, configuration))
		if err != nil {
			return err
		}
		_, err = p.drafts.Configure(t.Context(), tx, p.id, name, prepared)
		return err
	})
}

func (p storedProvider) enroll(t *testing.T, continued bool) string {
	t.Helper()
	id := uuid.NewString()
	if err := p.transact(t, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `INSERT INTO olp.secrets(id,purpose,key_version,ciphertext,expires_at) VALUES($1,'grant_enrollment',1,'\x00',now()+interval '1 hour')`, id); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `INSERT INTO olp.grant_enrollments(id,provider_id,slot_id,plugin_digest,profile_id,started_by,expires_at,continued_at)
			VALUES($1,$2,$3,repeat('0',64),'fixture-profile',$4,now()+interval '1 hour',CASE WHEN $5 THEN now() END)`, id, p.id, p.slot, p.owner, continued)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func (p storedProvider) enrolled(t *testing.T, enrollment string) bool {
	t.Helper()
	var rows, secrets int
	if err := p.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM olp.grant_enrollments WHERE id=$1),(SELECT count(*) FROM olp.secrets WHERE id=$1 AND purpose='grant_enrollment')`, enrollment).Scan(&rows, &secrets); err != nil {
		t.Fatal(err)
	}
	if rows != secrets {
		t.Fatalf("enrollment %s has %d rows but %d secrets", enrollment, rows, secrets)
	}
	return rows == 1
}

func (p storedProvider) etag(t *testing.T) string {
	t.Helper()
	var etag string
	if err := p.pool.QueryRow(t.Context(), `SELECT etag::text FROM olp.providers WHERE id=$1`, p.id).Scan(&etag); err != nil {
		t.Fatal(err)
	}
	return etag
}

func (p storedProvider) wantEvidence(t *testing.T, source string) {
	t.Helper()
	var encoded []byte
	if err := p.pool.QueryRow(t.Context(), `SELECT capabilities FROM olp.provider_models WHERE provider_id=$1`, p.id).Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	var capabilities []struct {
		Mode        string  `json:"mode"`
		Source      string  `json:"source"`
		CertifiedAt *string `json:"certified_at"`
		ToolCalls   bool    `json:"tool_calls"`
	}
	if err := json.Unmarshal(encoded, &capabilities); err != nil {
		t.Fatal(err)
	}
	if len(capabilities) != 2 {
		t.Fatalf("capabilities %s, want both declared modes kept", encoded)
	}
	for _, capability := range capabilities {
		if !capability.ToolCalls {
			t.Fatalf("%s mode reports tool call support %t after evidence became %s", capability.Mode, capability.ToolCalls, source)
		}
		if capability.Source != source || (capability.CertifiedAt != nil) != (source == "certified") {
			t.Fatalf("capabilities %s, want every one %s", encoded, source)
		}
	}
}

func TestProviderSlotRejectsPastedCredentialWithVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := newProviderAPITestEnv(t, nil)
	providerID, slotID := uuid.NewString(), uuid.NewString()
	etag := uuid.NewString()
	if _, err := env.pool.Exec(ctx, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by) VALUES($1,'slot-write-fixture','openai_compatible','draft',$2,$3,$3,$4)`,
		providerID, providerEndpoint, etag, env.ownerID); err != nil {
		t.Fatal(err)
	}
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	credID, _, err := env.server.Drafts().StoreCredential(ctx, tx, providerID, secrets.Sealed{Secret: "sk-existing"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO olp.provider_slots(id,provider_id,is_default,position,name,enabled,priority,weight,credential_id,restrictions,limits) VALUES($1,$2,true,0,'default',true,0,1,$3,'{}','{}')`,
		slotID, providerID, credID); err != nil {
		t.Fatal(err)
	}

	payload := `{"slot":{"name":"default","credential_version_id":` + strconv.Quote(credID) + `},"credential":"sk-pasted-conflict"}`
	res := env.call(t, http.MethodPut, "/api/v1/providers/"+providerID+"/credential-slots/"+slotID, payload, etag, uuid.NewString())
	if res.status != http.StatusUnprocessableEntity {
		t.Fatalf("ambiguous slot write HTTP %d: %s, want 422", res.status, res.body)
	}
	var problem struct {
		Type   string           `json:"type"`
		Errors map[string][]any `json:"errors"`
	}
	if err := json.Unmarshal(res.body, &problem); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(problem.Type, "/validation_failed") || len(problem.Errors["credential"]) == 0 {
		t.Fatalf("ambiguous slot write problem = %s, want validation_failed on credential", res.body)
	}
	var credCount int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM olp.provider_credentials WHERE provider_id=$1`, providerID).Scan(&credCount); err != nil {
		t.Fatal(err)
	}
	if credCount != 1 {
		t.Fatalf("provider credentials count = %d, want 1", credCount)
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
