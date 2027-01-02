//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/guardrails/definition"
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

func TestListSearchTreatsWildcardsLiterally(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID, _ := keyOwner(t, pool)
	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		providers.New(providers.Deps{Access: server, Secrets: security.store, Egress: &egress.Policy{}, Getenv: func(string) string { return "" }, Log: slog.New(slog.DiscardHandler)}).Register(mux)
		definition.NewAPI(server, nil).Register(mux)
	})
	// Only the "a_b%c" rows hold the wildcard characters themselves.
	for _, name := range []string{"a_b%c", "axbyc"} {
		providerID := uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by) VALUES($1,$2,'openai_compatible','draft',$3,$1,$1,$4)`,
			providerID, name, providerEndpoint, ownerID)
		mustExec(t, pool, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities) VALUES($1,$2,$3,$3,true,'[]')`,
			uuid.NewString(), providerID, name)
		mustExec(t, pool, `WITH guardrail AS (
			INSERT INTO olp.guardrails(id,name,type,latest_revision_id,etag,created_by) VALUES($1,$2,'builtin.regex',$3,$1,$4) RETURNING id
		) INSERT INTO olp.guardrail_revisions(id,guardrail_id,revision,created_by) SELECT $3,id,1,$4 FROM guardrail`,
			uuid.NewString(), name, uuid.NewString(), ownerID)
	}
	for _, path := range []string{"/api/v1/providers", "/api/v1/provider-models", "/api/v1/guardrails"} {
		for _, search := range []string{"%", "_"} {
			reply := expectStatus(t, path, client.call(t, http.MethodGet, path+"?search="+url.QueryEscape(search), "", ""), http.StatusOK)
			var body struct {
				Items []json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(reply.body, &body); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if len(body.Items) != 1 || !bytes.Contains(body.Items[0], []byte("a_b%c")) {
				t.Errorf("GET %s?search=%s returned %s, want only the row containing it", path, search, reply.body)
			}
		}
	}
}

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

type providerSummaryJSON struct {
	ID                       string     `json:"id"`
	Name                     string     `json:"name"`
	Kind                     string     `json:"kind"`
	VendorID                 *string    `json:"vendor_id"`
	ProjectID                *string    `json:"project_id"`
	ProjectName              *string    `json:"project_name"`
	State                    string     `json:"state"`
	ConnectorReady           bool       `json:"connector_ready"`
	ETag                     string     `json:"etag"`
	PendingActivation        bool       `json:"pending_activation"`
	ActiveRevision           *int       `json:"active_revision"`
	CreatedByEmail           *string    `json:"created_by_email"`
	LastProbeAt              *time.Time `json:"last_probe_at"`
	LastProbeStatus          *string    `json:"last_probe_status"`
	CreatedAt                time.Time  `json:"created_at"`
	UpdatedAt                time.Time  `json:"updated_at"`
	ModelCount               int64      `json:"model_count"`
	EnabledModelCount        int64      `json:"enabled_model_count"`
	CapabilityCount          int64      `json:"capability_count"`
	CertifiedCapabilityCount int64      `json:"certified_capability_count"`
}

func TestProviderListSummaryMatchesDetailAndReflectsPolicyAndRevocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	ownerID := uuid.NewString()
	projectID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1::uuid,'list-owner@example.com','Owner','owner',$1::uuid)`, ownerID)
	mustExec(t, pool, `INSERT INTO olp.projects(id,name,etag,created_by) VALUES($1::uuid,'Alpha Project',$1::uuid,$2::uuid)`, projectID, ownerID)

	pluginDigest := strings.Repeat("a", 64)
	pluginManifest := `{"name":"fixture","version":"1.0.0","origins":["https://api.example.com"],"profiles":[{"id":"fixture-chat","label":"Chat","dialect":"openai-chat","hosting":{"address":"https://api.example.com/v1","headers":{"Authorization":"Bearer {credential}"}}}]}`
	mustExec(t, pool, `INSERT INTO olp.plugins(digest,abi_version,manifest,module,size_bytes,etag,installed_by,approved_by,approved_at)
		VALUES($1,2,$2,'\x00',1,$3,$4,$4,now())`, pluginDigest, pluginManifest, uuid.NewString(), ownerID)

	type seed struct {
		id         string
		name       string
		kind       string
		state      string
		projectID  *string
		config     string
		withCred   bool
		withRev    bool
		withModels bool
	}
	seeds := []seed{
		{
			id:         uuid.NewString(),
			name:       "draft-openai",
			kind:       "openai",
			state:      "draft",
			projectID:  &projectID,
			config:     `{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{"vendor_id":"openai"}}`,
			withCred:   false,
			withModels: true,
		},
		{
			id:         uuid.NewString(),
			name:       "active-openai",
			kind:       "openai",
			state:      "active",
			projectID:  &projectID,
			config:     `{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{}}`,
			withCred:   true,
			withRev:    true,
			withModels: true,
		},
		{
			id:         uuid.NewString(),
			name:       "disabled-compatible-http",
			kind:       "openai_compatible",
			state:      "disabled",
			config:     `{"kind":"openai_compatible","auth_mode":"none","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:8080/v1","options":{}}`,
			withCred:   false,
			withModels: false,
		},
		{
			id:       uuid.NewString(),
			name:     "plugin-provider",
			kind:     "plugin",
			state:    "draft",
			config:   fmt.Sprintf(`{"kind":"plugin","auth_mode":"static_credential","profile_id":"fixture-chat","profile_revision":%q,"endpoint":"https://api.example.com/v1","options":{}}`, pluginDigest),
			withCred: true,
		},
		{
			id:       uuid.NewString(),
			name:     "credential-free-vertex",
			kind:     "vertex_ai",
			state:    "active",
			config:   `{"kind":"vertex_ai","auth_mode":"adc","profile_id":"vertex-gemini","profile_revision":"1","cloud_region":"us-central1","cloud_project":"proj-123","options":{}}`,
			withCred: false,
		},
	}

	var activeCredID string
	for _, s := range seeds {
		etag := uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,draft_dirty,created_by,project_id)
			VALUES($1::uuid,$2,$3,$4,$5,$6::uuid,$6::uuid,$7,$8::uuid,$9::uuid)`,
			s.id, s.name, s.kind, s.state, s.config, etag, s.state == "draft", ownerID, s.projectID)
		slotID := uuid.NewString()
		var credID *string
		if s.withCred {
			id := uuid.NewString()
			credID = &id
			if s.name == "active-openai" {
				activeCredID = id
			}
			mustExec(t, pool, `INSERT INTO olp.provider_credentials(id,provider_id,version)
				VALUES($1::uuid,$2::uuid,1)`, id, s.id)
		}
		mustExec(t, pool, `INSERT INTO olp.provider_slots(id,provider_id,is_default,position,name,credential_id,enabled,priority,weight,restrictions,limits)
			VALUES($1::uuid,$2::uuid,true,0,'default',$3::uuid,true,0,1,'{}','{}')`, slotID, s.id, credID)
		if s.withRev {
			revID := uuid.NewString()
			mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by,credential_version)
				VALUES($1::uuid,$2::uuid,1,$3,$4,'[]','[]',$5::uuid,$6::uuid,1)`, revID, s.id, s.name, s.config, etag, ownerID)
			mustExec(t, pool, `UPDATE olp.providers SET active_revision=1,active_revision_id=$2::uuid WHERE id=$1::uuid`, s.id, revID)
		}
		if s.withModels {
			mustExec(t, pool, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities)
				VALUES($1::uuid,$2::uuid,'m1','Model 1',true,'[{"capability":"chat","source":"certified"},{"capability":"embeddings","source":"declared"}]'::jsonb),
				($3::uuid,$2::uuid,'m2','Model 2',false,'[{"capability":"chat","source":"declared"}]'::jsonb)`,
				uuid.NewString(), s.id, uuid.NewString())
		}
	}

	makeClient := func(policy egress.Policy) *managementClient {
		return managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, api *access.Server, security managementSecurity) {
			providers.New(providers.Deps{Access: api, Secrets: security.store, Egress: &policy, Getenv: func(string) string { return "" }, Log: slog.New(slog.DiscardHandler)}).Register(mux)
		})
	}

	assertListMatchesDetail := func(t *testing.T, client *managementClient) map[string]providerSummaryJSON {
		t.Helper()
		res := client.call(t, http.MethodGet, "/api/v1/providers?limit=50", "", "")
		if res.status != http.StatusOK {
			t.Fatalf("GET /api/v1/providers returned HTTP %d: %s", res.status, res.body)
		}
		var listBody struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(res.body, &listBody); err != nil {
			t.Fatal(err)
		}
		if len(listBody.Items) != len(seeds) {
			t.Fatalf("listed %d providers, want %d", len(listBody.Items), len(seeds))
		}
		byName := make(map[string]providerSummaryJSON, len(seeds))
		for _, rawItem := range listBody.Items {
			var listItem providerSummaryJSON
			if err := json.Unmarshal(rawItem, &listItem); err != nil {
				t.Fatal(err)
			}
			byName[listItem.Name] = listItem

			detailRes := client.call(t, http.MethodGet, "/api/v1/providers/"+listItem.ID, "", "")
			if detailRes.status != http.StatusOK {
				t.Fatalf("GET /api/v1/providers/%s returned HTTP %d: %s", listItem.ID, detailRes.status, detailRes.body)
			}
			var detailProjected providerSummaryJSON
			if err := json.Unmarshal(detailRes.body, &detailProjected); err != nil {
				t.Fatal(err)
			}
			wantBytes, err := json.Marshal(detailProjected)
			if err != nil {
				t.Fatal(err)
			}
			gotBytes, err := json.Marshal(listItem)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(gotBytes, wantBytes) {
				t.Fatalf("provider %s summary mismatch:\nlist:   %s\ndetail: %s", listItem.Name, gotBytes, wantBytes)
			}
		}
		return byName
	}

	permissive := egress.Policy{
		Strict:          true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	permissiveClient := makeClient(permissive)
	items := assertListMatchesDetail(t, permissiveClient)
	if !items["disabled-compatible-http"].ConnectorReady {
		t.Fatalf("expected disabled-compatible-http to be ready under permissive egress")
	}
	if !items["active-openai"].ConnectorReady {
		t.Fatalf("expected active-openai to be ready before credential revocation")
	}
	if items["draft-openai"].ConnectorReady {
		t.Fatalf("expected draft-openai without credential to not be ready")
	}
	if items["plugin-provider"].VendorID != nil {
		t.Fatalf("expected plugin-provider vendor_id to be nil, got %q", *items["plugin-provider"].VendorID)
	}
	if items["active-openai"].ModelCount != 2 || items["active-openai"].EnabledModelCount != 1 || items["active-openai"].CapabilityCount != 3 || items["active-openai"].CertifiedCapabilityCount != 1 {
		t.Fatalf("unexpected model/capability counts: %+v", items["active-openai"])
	}

	// Tighten egress policy: plain HTTP 127.0.0.1 provider must become not ready.
	strictClient := makeClient(egress.Policy{Strict: true})
	strictItems := assertListMatchesDetail(t, strictClient)
	if strictItems["disabled-compatible-http"].ConnectorReady {
		t.Fatalf("expected disabled-compatible-http to become not ready under strict egress")
	}

	// Revoke active-openai credential: connector_ready must flip to false in list and detail.
	mustExec(t, pool, `UPDATE olp.provider_credentials SET revoked_at=now() WHERE id=$1::uuid`, activeCredID)
	revokedItems := assertListMatchesDetail(t, strictClient)
	if revokedItems["active-openai"].ConnectorReady {
		t.Fatalf("expected active-openai to become not ready after credential revocation")
	}

	// Verify EXPLAIN on listSummaryQuery: no provider_revisions/plugins joins, no full configuration output, Limit before provider_models.
	rows, err := pool.Query(ctx, "EXPLAIN (VERBOSE, FORMAT TEXT) "+providers.ListSummaryQuery(), "ffffffff-ffff-ffff-ffff-ffffffffffff", "", true, []string{}, 51)
	if err != nil {
		t.Fatalf("EXPLAIN listSummaryQuery failed: %v", err)
	}
	defer rows.Close()
	var planLines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		planLines = append(planLines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(planLines, "\n")
	for _, forbidden := range []string{"provider_revisions", "plugins"} {
		if strings.Contains(plan, forbidden) {
			t.Fatalf("EXPLAIN plan unexpectedly references %q:\n%s", forbidden, plan)
		}
	}
	if !strings.Contains(plan, "Limit") {
		t.Fatalf("EXPLAIN plan missing Limit node:\n%s", plan)
	}
	// The outermost Output line must not project raw p.configuration.
	for _, line := range planLines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Output:") {
			if strings.Contains(trimmed, "p.configuration,") || strings.HasSuffix(trimmed, "p.configuration") {
				t.Fatalf("EXPLAIN plan projects raw p.configuration column:\n%s", plan)
			}
			break
		}
	}
	t.Logf("EXPLAIN (VERBOSE) listSummaryQuery:\n%s", plan)
}

func TestProviderListLargeModelMetadataPerformance(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1::uuid,'bench-owner@example.com','Owner','owner',$1::uuid)`, ownerID)

	var cfgBuilder strings.Builder
	cfgBuilder.WriteString(`{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{"vendor_id":"openai","models":{`)
	for i := range 200 {
		if i > 0 {
			cfgBuilder.WriteByte(',')
		}
		fmt.Fprintf(&cfgBuilder, `"model-%03d":{"context_window":128000,"max_output_tokens":16384,"input_price_per_million":"2.50","output_price_per_million":"10.00","notes":"benchmark model metadata"}`, i)
	}
	cfgBuilder.WriteString(`}}}`)
	largeConfig := cfgBuilder.String()

	for i := range 200 {
		id := uuid.NewString()
		etag := uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by)
			VALUES($1::uuid,$2,'openai','active',$3,$4::uuid,$4::uuid,$5::uuid)`,
			id, fmt.Sprintf("provider-%03d", i), largeConfig, etag, ownerID)
	}

	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, api *access.Server, security managementSecurity) {
		providers.New(providers.Deps{Access: api, Secrets: security.store, Egress: &egress.Policy{Strict: true}, Getenv: func(string) string { return "" }, Log: slog.New(slog.DiscardHandler)}).Register(mux)
	})

	// Warm up prepared statements/connection pool.
	warm := client.call(t, http.MethodGet, "/api/v1/providers?limit=200", "", "")
	if warm.status != http.StatusOK {
		t.Fatalf("warmup returned HTTP %d: %s", warm.status, warm.body)
	}

	var beforeMem, afterMem runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&beforeMem)
	start := time.Now()
	res := client.call(t, http.MethodGet, "/api/v1/providers?limit=200", "", "")
	elapsed := time.Since(start)
	runtime.ReadMemStats(&afterMem)
	if res.status != http.StatusOK {
		t.Fatalf("GET /api/v1/providers?limit=200 returned HTTP %d: %s", res.status, res.body)
	}
	var body struct {
		Items []providerSummaryJSON `json:"items"`
	}
	if err := json.Unmarshal(res.body, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != 200 {
		t.Fatalf("returned %d providers, want 200", len(body.Items))
	}
	t.Logf("GET /api/v1/providers?limit=200 (200 providers x %d-byte config): elapsed=%v, total_alloc_bytes=%d, response_bytes=%d",
		len(largeConfig), elapsed, afterMem.TotalAlloc-beforeMem.TotalAlloc, len(res.body))
}

func TestProviderRevisionsEndpointsEquivalenceAndExplain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	ownerID := uuid.NewString()
	providerID := uuid.NewString()
	etag := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1::uuid,'rev-owner@example.com','Owner','owner',$1::uuid)`, ownerID)
	mustExec(t, pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by)
		VALUES($1::uuid,'rev-provider','openai','active',$2,$3::uuid,$3::uuid,$4::uuid)`,
		providerID, `{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{}}`, etag, ownerID)

	rev1ID := "00000000-0000-0000-0000-000000000001"
	rev2ID := "00000000-0000-0000-0000-000000000002"
	rev3ID := "00000000-0000-0000-0000-000000000003"
	certAt := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)

	rev1Config := `{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{}}`
	rev1Models := []routing.RevisionModel{
		{
			ID:            "10000000-0000-0000-0000-000000000001",
			UpstreamModel: "gpt-4o-mini",
			DisplayName:   "GPT-4o Mini",
			Capabilities: []routing.RevisionCapability{
				{Operation: "chat", Surface: "openai", Mode: "sync", Source: "declared"},
			},
		},
		{
			ID:            "10000000-0000-0000-0000-000000000003",
			UpstreamModel: "gpt-4o",
			DisplayName:   "GPT-4o",
			Capabilities: []routing.RevisionCapability{
				{Operation: "chat", Surface: "openai", Mode: "sync", Source: "certified", ToolCalls: true, CertifiedAt: &certAt},
				{Operation: "embeddings", Surface: "openai", Mode: "sync", Source: "declared"},
			},
		},
		{
			ID:            "10000000-0000-0000-0000-000000000002",
			UpstreamModel: "o3-mini",
			DisplayName:   "o3-mini",
			Capabilities: []routing.RevisionCapability{
				{Operation: "chat", Surface: "openai", Mode: "sync", Source: "certified"},
			},
		},
	}
	rev1Slots := `[{"id":"slot-1","name":"default","default":true,"credential_version":2}]`
	rev1ETag := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,credential_version,source_etag,activated_by,activated_at)
		VALUES($1::uuid,$2::uuid,1,'rev-one',$3,$4::jsonb,$5::jsonb,2,$6::uuid,$7::uuid,$8)`,
		rev1ID, providerID, rev1Config, encoded(t, rev1Models), rev1Slots, rev1ETag, ownerID, time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC))

	rev2Config := `{"kind":"vertex_ai","auth_mode":"adc","profile_id":"vertex-gemini","profile_revision":"1","cloud_region":"us-central1","cloud_project":"proj-123","options":{}}`
	rev2ETag := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,credential_version,source_etag,activated_by,activated_at)
		VALUES($1::uuid,$2::uuid,2,'rev-two',$3,'[]'::jsonb,'[]'::jsonb,NULL,$4::uuid,$5::uuid,$6)`,
		rev2ID, providerID, rev2Config, rev2ETag, ownerID, time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC))

	// Revision 3 has a model without capabilities and a model with null capabilities.
	rev3Config := `{"kind":"openai_compatible","auth_mode":"none","profile_id":"compatible-chat","profile_revision":"1","endpoint":"http://127.0.0.1:8080/v1","options":{}}`
	rev3ModelsRaw := `[{"id":"20000000-0000-0000-0000-000000000001","upstream_model":"local-a","display_name":"Local A"},{"id":"20000000-0000-0000-0000-000000000002","upstream_model":"local-b","display_name":"Local B","capabilities":null}]`
	rev3ETag := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,credential_version,source_etag,activated_by,activated_at)
		VALUES($1::uuid,$2::uuid,3,'rev-three',$3,$4::jsonb,'[]'::jsonb,NULL,$5::uuid,$6::uuid,$7)`,
		rev3ID, providerID, rev3Config, rev3ModelsRaw, rev3ETag, ownerID, time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC))

	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, api *access.Server, security managementSecurity) {
		providers.New(providers.Deps{Access: api, Secrets: security.store, Egress: &egress.Policy{Strict: true}, Getenv: func(string) string { return "" }, Log: slog.New(slog.DiscardHandler)}).Register(mux)
	})

	type revSummaryJSON struct {
		ID                          string    `json:"id"`
		ProviderID                  string    `json:"provider_id"`
		Revision                    int       `json:"revision"`
		Name                        string    `json:"name"`
		ConnectorReady              bool      `json:"connector_ready"`
		ActivatedBy                 string    `json:"activated_by"`
		ActivatedAt                 time.Time `json:"activated_at"`
		ModelCount                  int64     `json:"model_count"`
		EnabledModelCount           int64     `json:"enabled_model_count"`
		CapabilityCount             int64     `json:"capability_count"`
		CertifiedCapabilityCount    int64     `json:"certified_capability_count"`
		HistoricalCredentialVersion *int      `json:"historical_credential_version"`
	}
	type revListItemJSON struct {
		revSummaryJSON
		Kind string `json:"kind"`
	}
	type revDetailJSON struct {
		revSummaryJSON
		Configuration connection.Configuration `json:"configuration"`
		SourceETag    string                   `json:"source_etag"`
	}

	// 1. Paginate GET /revisions (limit=2) and collect all 3 items in DESC id order.
	var listItems []revListItemJSON
	cursor := ""
	for {
		path := "/api/v1/providers/" + providerID + "/revisions?limit=2"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		res := client.call(t, http.MethodGet, path, "", "")
		if res.status != http.StatusOK {
			t.Fatalf("GET %s returned HTTP %d: %s", path, res.status, res.body)
		}
		var pageBody struct {
			Items      []revListItemJSON `json:"items"`
			NextCursor *string           `json:"next_cursor"`
		}
		if err := json.Unmarshal(res.body, &pageBody); err != nil {
			t.Fatal(err)
		}
		listItems = append(listItems, pageBody.Items...)
		if pageBody.NextCursor == nil {
			break
		}
		cursor = *pageBody.NextCursor
	}
	if len(listItems) != 3 {
		t.Fatalf("listed %d revisions, want 3", len(listItems))
	}
	if listItems[0].ID != rev3ID || listItems[1].ID != rev2ID || listItems[2].ID != rev1ID {
		t.Fatalf("unexpected revision order: %s, %s, %s", listItems[0].ID, listItems[1].ID, listItems[2].ID)
	}
	if listItems[2].Kind != "openai" || listItems[2].ModelCount != 3 || listItems[2].EnabledModelCount != 3 || listItems[2].CapabilityCount != 4 || listItems[2].CertifiedCapabilityCount != 2 || listItems[2].HistoricalCredentialVersion == nil || *listItems[2].HistoricalCredentialVersion != 2 || !listItems[2].ConnectorReady {
		t.Fatalf("unexpected rev1 list item: %+v", listItems[2])
	}
	if listItems[1].Kind != "vertex_ai" || listItems[1].ModelCount != 0 || listItems[1].CapabilityCount != 0 || listItems[1].CertifiedCapabilityCount != 0 || listItems[1].HistoricalCredentialVersion != nil {
		t.Fatalf("unexpected rev2 list item: %+v", listItems[1])
	}
	if listItems[0].Kind != "openai_compatible" || listItems[0].ModelCount != 2 || listItems[0].CapabilityCount != 0 || listItems[0].CertifiedCapabilityCount != 0 {
		t.Fatalf("unexpected rev3 list item: %+v", listItems[0])
	}

	// 2. Verify GET /revisions/{revision_id} by both numeric revision and UUID matches list summary and normalized configuration.
	for _, tc := range []struct {
		ref      string
		wantItem revListItemJSON
		rawCfg   string
		etag     string
	}{
		{"1", listItems[2], rev1Config, rev1ETag},
		{rev1ID, listItems[2], rev1Config, rev1ETag},
		{"2", listItems[1], rev2Config, rev2ETag},
		{rev2ID, listItems[1], rev2Config, rev2ETag},
		{"3", listItems[0], rev3Config, rev3ETag},
	} {
		res := client.call(t, http.MethodGet, "/api/v1/providers/"+providerID+"/revisions/"+tc.ref, "", "")
		if res.status != http.StatusOK {
			t.Fatalf("GET revision %s returned HTTP %d: %s", tc.ref, res.status, res.body)
		}
		var detail revDetailJSON
		if err := json.Unmarshal(res.body, &detail); err != nil {
			t.Fatal(err)
		}
		wantCfg, err := connection.Decode([]byte(tc.rawCfg))
		if err != nil {
			t.Fatal(err)
		}
		wantDetail := revDetailJSON{
			revSummaryJSON: tc.wantItem.revSummaryJSON,
			Configuration:  wantCfg,
			SourceETag:     tc.etag,
		}
		gotBytes, _ := json.Marshal(detail)
		wantBytes, _ := json.Marshal(wantDetail)
		if !bytes.Equal(gotBytes, wantBytes) {
			t.Fatalf("revision %s detail mismatch:\ngot:  %s\nwant: %s", tc.ref, gotBytes, wantBytes)
		}
	}

	// 3. Verify GET /revisions/{revision_id}/models pagination, bytewise DESC ordering, and empty pages.
	type modelJSON struct {
		ID            string `json:"id"`
		UpstreamModel string `json:"upstream_model"`
		DisplayName   string `json:"display_name"`
		Enabled       bool   `json:"enabled"`
		Capabilities  []struct {
			Operation   string     `json:"operation"`
			Surface     string     `json:"surface"`
			Mode        string     `json:"mode"`
			Source      string     `json:"source"`
			CertifiedAt *time.Time `json:"certified_at"`
			ToolCalls   bool       `json:"tool_calls"`
		} `json:"capabilities"`
	}
	var collectedModels []modelJSON
	modelCursor := ""
	for {
		path := "/api/v1/providers/" + providerID + "/revisions/1/models?limit=2"
		if modelCursor != "" {
			path += "&cursor=" + modelCursor
		}
		res := client.call(t, http.MethodGet, path, "", "")
		if res.status != http.StatusOK {
			t.Fatalf("GET %s returned HTTP %d: %s", path, res.status, res.body)
		}
		var pageBody struct {
			Items      []modelJSON `json:"items"`
			NextCursor *string     `json:"next_cursor"`
		}
		if err := json.Unmarshal(res.body, &pageBody); err != nil {
			t.Fatal(err)
		}
		collectedModels = append(collectedModels, pageBody.Items...)
		if pageBody.NextCursor == nil {
			break
		}
		modelCursor = *pageBody.NextCursor
	}
	if len(collectedModels) != 3 {
		t.Fatalf("collected %d models, want 3", len(collectedModels))
	}
	if collectedModels[0].ID != "10000000-0000-0000-0000-000000000003" || collectedModels[1].ID != "10000000-0000-0000-0000-000000000002" || collectedModels[2].ID != "10000000-0000-0000-0000-000000000001" {
		t.Fatalf("unexpected model order: %+v", collectedModels)
	}
	if !collectedModels[0].Enabled || len(collectedModels[0].Capabilities) != 2 || !collectedModels[0].Capabilities[0].ToolCalls {
		t.Fatalf("unexpected first model payload: %+v", collectedModels[0])
	}

	// Empty models array on rev2 returns 200 with empty items.
	emptyRes := client.call(t, http.MethodGet, "/api/v1/providers/"+providerID+"/revisions/"+rev2ID+"/models", "", "")
	if emptyRes.status != http.StatusOK {
		t.Fatalf("GET rev2 models returned HTTP %d: %s", emptyRes.status, emptyRes.body)
	}
	if !bytes.Equal(bytes.TrimSpace(emptyRes.body), []byte(`{"items":[],"next_cursor":null}`)) {
		t.Fatalf("GET rev2 models body = %s, want empty list", emptyRes.body)
	}

	// Cursor smaller than all model IDs returns 200 with empty items (not 404).
	pastCursorRes := client.call(t, http.MethodGet, "/api/v1/providers/"+providerID+"/revisions/1/models?cursor=MDAwMDAwMDAtMDAwMC0wMDAwLTAwMDAtMDAwMDAwMDAwMDAw", "", "")
	if pastCursorRes.status != http.StatusOK || !bytes.Equal(bytes.TrimSpace(pastCursorRes.body), []byte(`{"items":[],"next_cursor":null}`)) {
		t.Fatalf("GET rev1 models past cursor returned HTTP %d: %s", pastCursorRes.status, pastCursorRes.body)
	}

	// 4. Verify 404 on unknown numeric, unknown UUID, and invalid revision refs.
	for _, ref := range []string{"999", uuid.NewString(), "not-a-uuid"} {
		for _, suffix := range []string{"", "/models"} {
			res := client.call(t, http.MethodGet, "/api/v1/providers/"+providerID+"/revisions/"+ref+suffix, "", "")
			if res.status != http.StatusNotFound {
				t.Fatalf("GET revision %s%s returned HTTP %d, want 404: %s", ref, suffix, res.status, res.body)
			}
		}
	}

	// 5. EXPLAIN (VERBOSE, FORMAT TEXT) regression assertions.
	explainPlan := func(query string, args ...any) (string, []string) {
		t.Helper()
		rows, err := pool.Query(ctx, "EXPLAIN (VERBOSE, FORMAT TEXT) "+query, args...)
		if err != nil {
			t.Fatalf("EXPLAIN failed: %v", err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n"), lines
	}
	outerOutput := func(lines []string) string {
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "Output:") {
				return trimmed
			}
		}
		return ""
	}

	hasRawColumn := func(outputLine, col string) bool {
		return strings.Contains(outputLine, col+",") || strings.HasSuffix(outputLine, col)
	}

	listPlan, listLines := explainPlan(providers.RevisionListQuery(), providerID, "ffffffff-ffff-ffff-ffff-ffffffffffff", 51)
	if !strings.Contains(listPlan, "Limit") {
		t.Fatalf("RevisionListQuery plan missing Limit node:\n%s", listPlan)
	}
	for _, forbidden := range []string{"r.slots", "r.source_etag"} {
		if strings.Contains(listPlan, forbidden) {
			t.Fatalf("RevisionListQuery plan unexpectedly references %q:\n%s", forbidden, listPlan)
		}
	}
	listOut := outerOutput(listLines)
	for _, forbidden := range []string{"r.configuration", "r.models", "r.slots", "r.source_etag"} {
		if hasRawColumn(listOut, forbidden) {
			t.Fatalf("RevisionListQuery outermost Output projects raw %q:\n%s", forbidden, listPlan)
		}
	}

	detailPlan, detailLines := explainPlan(providers.RevisionDetailQuery(), providerID, rev1ID)
	detailOut := outerOutput(detailLines)
	for _, forbidden := range []string{"r.models", "r.slots"} {
		if hasRawColumn(detailOut, forbidden) {
			t.Fatalf("RevisionDetailQuery outermost Output projects raw %q:\n%s", forbidden, detailPlan)
		}
	}

	modelsPlan, modelsLines := explainPlan(providers.RevisionModelsQuery(), providerID, rev1ID, "ffffffff-ffff-ffff-ffff-ffffffffffff", 21)
	if !strings.Contains(modelsPlan, "Limit") {
		t.Fatalf("RevisionModelsQuery plan missing Limit node:\n%s", modelsPlan)
	}
	modelsOut := outerOutput(modelsLines)
	for _, forbidden := range []string{"r.configuration", "r.models", "r.slots", "r.source_etag"} {
		if hasRawColumn(modelsOut, forbidden) {
			t.Fatalf("RevisionModelsQuery outermost Output projects raw %q:\n%s", forbidden, modelsPlan)
		}
	}
	t.Logf("EXPLAIN (VERBOSE) RevisionListQuery:\n%s", listPlan)
}

func TestProviderRevisionsLargeCatalogPerformance(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID := uuid.NewString()
	providerID := uuid.NewString()
	etag := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1::uuid,'rev-bench-owner@example.com','Owner','owner',$1::uuid)`, ownerID)

	var cfgBuilder strings.Builder
	cfgBuilder.WriteString(`{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{"vendor_id":"openai","models":{`)
	for i := range 200 {
		if i > 0 {
			cfgBuilder.WriteByte(',')
		}
		fmt.Fprintf(&cfgBuilder, `"model-%03d":{"context_window":128000,"max_output_tokens":16384,"input_price_per_million":"2.50","output_price_per_million":"10.00","notes":"benchmark model metadata"}`, i)
	}
	cfgBuilder.WriteString(`}}}`)
	largeConfig := cfgBuilder.String()

	var modelsBuilder strings.Builder
	modelsBuilder.WriteByte('[')
	for i := range 200 {
		if i > 0 {
			modelsBuilder.WriteByte(',')
		}
		fmt.Fprintf(&modelsBuilder, `{"id":"00000000-0000-0000-0000-%012d","upstream_model":"model-%03d","display_name":"Model %03d","capabilities":[{"operation":"chat","surface":"openai","mode":"sync","source":"certified","tool_calls":true},{"operation":"embeddings","surface":"openai","mode":"sync","source":"declared"}]}`, i+1, i, i)
	}
	modelsBuilder.WriteByte(']')
	largeModels := modelsBuilder.String()
	slots := `[{"id":"slot-1","name":"default","default":true,"credential_version":1}]`

	mustExec(t, pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by)
		VALUES($1::uuid,'bench-provider','openai','active',$2,$3::uuid,$3::uuid,$4::uuid)`,
		providerID, largeConfig, etag, ownerID)

	for rev := 1; rev <= 50; rev++ {
		revID := fmt.Sprintf("00000000-0000-0000-0001-%012d", rev)
		mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,credential_version,source_etag,activated_by)
			VALUES($1::uuid,$2::uuid,$3,$4,$5,$6::jsonb,$7::jsonb,1,$8::uuid,$9::uuid)`,
			revID, providerID, rev, fmt.Sprintf("revision-%02d", rev), largeConfig, largeModels, slots, uuid.NewString(), ownerID)
	}

	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, api *access.Server, security managementSecurity) {
		providers.New(providers.Deps{Access: api, Secrets: security.store, Egress: &egress.Policy{Strict: true}, Getenv: func(string) string { return "" }, Log: slog.New(slog.DiscardHandler)}).Register(mux)
	})

	measure := func(label, path string) {
		t.Helper()
		warm := client.call(t, http.MethodGet, path, "", "")
		if warm.status != http.StatusOK {
			t.Fatalf("warmup %s returned HTTP %d: %s", label, warm.status, warm.body)
		}
		var beforeMem, afterMem runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&beforeMem)
		start := time.Now()
		res := client.call(t, http.MethodGet, path, "", "")
		elapsed := time.Since(start)
		runtime.ReadMemStats(&afterMem)
		if res.status != http.StatusOK {
			t.Fatalf("%s returned HTTP %d: %s", label, res.status, res.body)
		}
		t.Logf("%s (50 revisions x 200 models, %d-byte config, %d-byte models): elapsed=%v, total_alloc_bytes=%d, response_bytes=%d",
			label, len(largeConfig), len(largeModels), elapsed, afterMem.TotalAlloc-beforeMem.TotalAlloc, len(res.body))
	}

	measure("GET /revisions?limit=50", "/api/v1/providers/"+providerID+"/revisions?limit=50")
	measure("GET /revisions/50", "/api/v1/providers/"+providerID+"/revisions/50")
	measure("GET /revisions/50/models?limit=20", "/api/v1/providers/"+providerID+"/revisions/50/models?limit=20")
}
