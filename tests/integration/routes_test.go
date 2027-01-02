//go:build integration

package integration_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/promotion/admin"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routes/simulate"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/harness"
)

// A budget group's lifetime cap is a cost cap to the gateway, so the preview
// refuses work that has no cost bound under it.
func TestRoutingPreviewAppliesBudgetGroupLifetimeCap(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, projectID := keyOwner(t, pool)
	client := managementHTTPAs(t, pool, owner, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		simulate.NewAPI(server, simulate.Config{}).Register(mux)
	})
	providerID, targetID := uuid.NewString(), uuid.NewString()
	route := routing.Route{
		ID: uuid.NewString(), Slug: "decide", Operations: []string{"decision"}, OverallTimeout: 1000, MaxAttempts: 1, ProjectID: &projectID,
		Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
		Targets:  []routing.Target{{ID: targetID, RoutingID: targetID, ProviderID: providerID, ProviderModel: "model", Weight: 1, Timeout: 1000}},
	}
	route.RoutingID = route.ID
	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1},
		Routes:     map[string]routing.Route{route.Slug: route},
		Providers: map[string]routing.Provider{providerID: {
			ID: providerID, Name: "decider", Enabled: true, RevisionID: uuid.NewString(), ProjectID: &projectID,
			Identity:     config.Identity[string]{Kind: "gemini", ProfileID: "gemini-decisions", ProfileRevision: "1"},
			Options:      config.Options[string]{VendorID: "google"},
			Capabilities: []routing.Capability{{Model: "model", Operation: "decision", Surface: "gemini", Mode: "unary"}},
			Slots:        []routing.Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}},
		}},
	}
	if err := snapshot.Compile(); err != nil {
		t.Fatal(err)
	}
	digest, err := snapshot.Digest()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `INSERT INTO olp.runtime_releases(id,sequence,sha256,snapshot,created_by) VALUES($1,1,$2,$3,$4)`,
		uuid.NewString(), digest, encoded(t, snapshot), owner)
	groupID, keyID := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.budget_groups(id,name,project_id,etag,created_by,total_cost_limit) VALUES($1,'lifetime',$2,$1,$3,10)`, groupID, projectID, owner)
	mustExec(t, pool, `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id,budget_group_id)
		VALUES($1::uuid,$1::text,decode(repeat('00',32),'hex'),'preview',$2,'{"scopes":["inference"]}',$1::uuid,$3,$4)`, keyID, owner, projectID, groupID)

	reply := expectStatus(t, "preview", client.call(t, "POST", "/api/v1/routing/simulate", "",
		string(encoded(t, map[string]any{"operation": map[string]any{"operation": "decision", "route": route.Slug}, "surface": "gemini", "mode": "unary", "api_key_id": keyID}))), http.StatusOK)
	var decisions []routing.Decision
	if err := json.Unmarshal(reply.body, &decisions); err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 1 || decisions[0].Eligible || decisions[0].Reason == nil || *decisions[0].Reason != routing.UnboundedWorkBudget {
		t.Fatalf("preview = %s, want an %s refusal", reply.body, routing.UnboundedWorkBudget)
	}
}

func TestRoutePromotionComparesNormalizedDraft(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, projectID := keyOwner(t, pool)
	client := managementHTTPAs(t, pool, owner, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		(&routes.Server{Access: server}).Register(mux)
		policy := &egress.Policy{}
		drafts := providers.New(providers.Deps{Access: server, Egress: policy, Secrets: security.store, Getenv: func(string) string { return "" }}).Drafts()
		admin.NewAPI(admin.Deps{Access: server, Egress: policy, Secrets: security.store, Drafts: drafts}).Register(mux)
	})
	primary := uuid.NewString()
	for name, id := range map[string]string{"Primary": primary, "Backup": uuid.NewString()} {
		mustExec(t, pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by)
			VALUES($1,$2,'bedrock','draft','{"kind":"bedrock","auth_mode":"default_chain","profile_id":"bedrock-converse","profile_revision":"1","cloud_region":"us-east-1"}',$1,$1,$3)`, id, name, owner)
		mustExec(t, pool, `INSERT INTO olp.provider_slots(id,provider_id,is_default,position,name,enabled,priority,weight,restrictions,limits)
			VALUES($1,$2,true,0,'default',true,0,1,'{}','{}')`, uuid.NewString(), id)
		mustExec(t, pool, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities)
			VALUES($1,$2,'Model','Model',true,'[]'),($3,$2,'model','model',true,'[]')`, uuid.NewString(), id, uuid.NewString())
	}
	draft := routes.DraftInput{
		Slug: "chat", Operations: []string{"generation"}, OverallTimeoutMS: 1000, MaxAttempts: 1,
		Targets: []routes.TargetInput{{ProviderID: &primary, ProviderModel: new("Model"), Weight: 1, TimeoutMS: 1000}},
	}
	expectStatus(t, "create draft", client.call(t, "POST", "/api/v1/route-drafts", "", string(encoded(t, draft))), http.StatusCreated)
	projectDraft := draft
	projectDraft.Slug, projectDraft.ProjectID = "project-chat", &projectID
	expectStatus(t, "project draft with shared provider", client.call(t, "POST", "/api/v1/route-drafts", "", string(encoded(t, projectDraft))), http.StatusCreated)
	exported := expectStatus(t, "export providers", client.call(t, "GET", "/api/v1/configuration/export", "", ""), http.StatusOK)
	var artifact contract.ConfigurationExportResponse
	if err := json.Unmarshal(exported.body, &artifact); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		provider, model string
		operations      []string
		want            contract.ConfigurationPlanItemAction
	}{
		{"PRIMARY", "Model", draft.Operations, "noop"},
		{"Primary", "Model", []string{"generation", "generation"}, "noop"},
		{"Primary", "Model", []string{}, "noop"},
		{"Backup", "Model", draft.Operations, "stage"},
		{"Primary", "model", draft.Operations, "stage"},
		{"Primary", "Model", []string{"generation", "embeddings"}, "stage"},
	} {
		request := contract.ConfigurationPromotionRequest{Document: contract.ConfigurationDocument{
			ApiVersion: artifact.Document.ApiVersion, Providers: artifact.Document.Providers,
			Projects: []contract.ConfigurationProjectEntry{}, Pricing: artifact.Document.Pricing,
			Routes: []contract.ConfigurationRouteEntry{{
				Slug: draft.Slug, Project: nullable.NewNullNullable[string](), Operations: tc.operations, OverallTimeoutMs: 1000, MaxAttempts: 1,
				RoutingPolicy: nullable.NewNullNullable[contract.RoutingPolicy](),
				Targets:       []contract.ConfigurationRouteTarget{{Provider: tc.provider, ProviderModel: tc.model, Weight: 1, TimeoutMs: 1000}},
			}, {
				Slug: projectDraft.Slug, Project: nullable.NewNullableWithValue(artifact.Document.Projects[0].Name), Operations: projectDraft.Operations, OverallTimeoutMs: 1000, MaxAttempts: 1,
				RoutingPolicy: nullable.NewNullNullable[contract.RoutingPolicy](),
				Targets:       []contract.ConfigurationRouteTarget{{Provider: "Primary", ProviderModel: "Model", Weight: 1, TimeoutMs: 1000}},
			}},
		}}
		result := expectStatus(t, "plan", client.call(t, "POST", "/api/v1/configuration/plan", "", string(encoded(t, request))), http.StatusOK)
		var plan contract.ConfigurationPlanResponse
		if err := json.Unmarshal(result.body, &plan); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(plan.Actions, func(item contract.ConfigurationPlanItem) bool {
			return item.Kind == "route" && item.Key == projectDraft.Slug && item.Action == "noop"
		}) {
			t.Errorf("project draft with shared provider should be unchanged, got %s", result.body)
		}
		if len(plan.Conflicts) != 0 || len(plan.Blockers) != 0 || !slices.ContainsFunc(plan.Actions, func(item contract.ConfigurationPlanItem) bool {
			return item.Kind == "route" && item.Key == draft.Slug && item.Action == tc.want
		}) {
			t.Errorf("plan for %s/%s %v = %s, want route %s", tc.provider, tc.model, tc.operations, result.body, tc.want)
		}
	}
}

func routePublicationClient(t *testing.T, f usageFixture) (*managementClient, string) {
	t.Helper()
	pool := f.pool
	client := managementHTTPAs(t, pool, f.ownerID, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		(&routes.Server{Access: server}).Register(mux)
	})
	modelID, revisionID := uuid.NewString(), uuid.NewString()
	model := routing.RevisionModel{
		ID: modelID, UpstreamModel: "model", DisplayName: "Model",
		Capabilities: []routing.RevisionCapability{{Operation: "generation", Surface: "openai", Mode: "unary", Source: "certified"}},
	}
	mustExec(t, pool, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities)
		VALUES($1,$2,$3,$4,true,$5)`, modelID, f.providerID, model.UpstreamModel, model.DisplayName, encoded(t, model.Capabilities))
	mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by)
		SELECT $2,id,1,name,$4,$3,'[]',etag,created_by FROM olp.providers WHERE id=$1`, f.providerID, revisionID, encoded(t, []routing.RevisionModel{model}), providerEndpoint)
	mustExec(t, pool, `UPDATE olp.providers SET state='active',active_revision=1,active_revision_id=$2 WHERE id=$1`, f.providerID, revisionID)

	return client, modelID
}

func TestRouteDirectPublication(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	client, modelID := routePublicationClient(t, f)
	input := routes.DraftInput{
		Slug: "chat", ProjectID: &f.projectID, Targets: []routes.TargetInput{{ProviderModelID: &modelID}},
		Fidelity: json.RawMessage(`{"mode":"transformed"}`),
	}
	body := string(encoded(t, input))
	draft := expectStatus(t, "independent draft", client.call(t, "POST", "/api/v1/route-drafts", "", body), http.StatusCreated)
	createKey := uuid.NewString()
	created := expectStatus(t, "create", client.call(t, "POST", "/api/v1/routes", "", body, createKey), http.StatusCreated)
	type revision struct {
		Fidelity   routing.RouteFidelity
		ID         string
		Revision   int
		Targets    []routing.PublishedTarget
		Policy     routing.Policy `json:"routing_policy"`
		Operations []string
	}
	type published struct {
		ID        string
		ProjectID string   `json:"project_id"`
		Latest    revision `json:"latest_revision"`
	}
	var first published
	if err := json.Unmarshal(created.body, &first); err != nil || first.ID == "" || created.location != "/api/v1/routes/"+first.ID || created.etag == "" ||
		first.ProjectID != f.projectID || first.Latest.Revision != 1 || !slices.Equal(first.Latest.Operations, []string{"generation"}) ||
		len(first.Latest.Targets) != 1 || first.Latest.Targets[0].ID == "" || first.Latest.Targets[0].Weight != 100 {
		t.Fatalf("unexpected create response %s (%v)", created.body, err)
	}
	replay := expectStatus(t, "replay create", client.call(t, "POST", "/api/v1/routes", "", body, createKey), http.StatusCreated)
	if replay.etag != created.etag || replay.location != created.location {
		t.Fatalf("create replay returned %s %s", replay.location, replay.etag)
	}
	expectStatus(t, "duplicate slug", client.call(t, "POST", "/api/v1/routes", "", body), http.StatusConflict)
	policy := routing.Policy{AllowedStrategies: []string{"cost"}}
	mustExec(t, pool, "UPDATE olp.route_revisions SET routing_policy=$2 WHERE id=$1", first.Latest.ID, encoded(t, policy))
	update := routes.DraftInput{
		Slug:    input.Slug,
		Targets: []routes.TargetInput{{ProviderID: &f.providerID, ProviderModel: new("model"), Weight: 42}},
	}
	updateBody := string(encoded(t, update))
	key := uuid.NewString()
	put := func(key string) apiResult {
		return client.call(t, "PUT", created.location, created.etag, updateBody, key)
	}
	updated := expectStatus(t, "update", put(key), http.StatusOK)
	var second published
	if err := json.Unmarshal(updated.body, &second); err != nil || second.ID != first.ID || second.ProjectID != f.projectID ||
		updated.etag == "" || updated.etag == created.etag || second.Latest.Revision != 2 || second.Latest.ID == first.Latest.ID ||
		second.Latest.Fidelity.Mode != routing.FidelityTransformed || !routes.SamePolicy(&second.Latest.Policy, &policy) || len(second.Latest.Targets) != 1 ||
		second.Latest.Targets[0].ID != first.Latest.Targets[0].ID || second.Latest.Targets[0].Weight != 42 {
		t.Fatalf("unexpected update response %s (%v)", updated.body, err)
	}
	if got := expectStatus(t, "replay update", put(key), http.StatusOK); got.etag != updated.etag {
		t.Fatalf("update replay returned %s", got.etag)
	}
	expectStatus(t, "stale update", put(uuid.NewString()), http.StatusPreconditionFailed)
	original := expectStatus(t, "read original revision", client.call(t, "GET", created.location+"/revisions/1", "", ""), http.StatusOK)
	var stored revision
	if err := json.Unmarshal(original.body, &stored); err != nil || stored.ID != first.Latest.ID || len(stored.Targets) != 1 || stored.Targets[0].Weight != 100 {
		t.Fatalf("unexpected original revision %s (%v)", original.body, err)
	}
	after := expectStatus(t, "read independent draft", client.call(t, "GET", draft.location, "", ""), http.StatusOK)
	var independent struct {
		State   string
		Targets []routing.PublishedTarget
	}
	if err := json.Unmarshal(after.body, &independent); err != nil || after.etag != draft.etag || independent.State != "draft" ||
		len(independent.Targets) != 1 || independent.Targets[0].Weight != 100 || independent.Targets[0].ID == first.Latest.Targets[0].ID {
		t.Fatalf("publication changed draft %s (%v)", after.body, err)
	}
}

func TestRouteDraftRechecksDisabledProvider(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	client, modelID := routePublicationClient(t, f)
	draft := routes.DraftInput{
		Slug: "chat", ProjectID: &f.projectID, Operations: []string{"generation"}, OverallTimeoutMS: 1000, MaxAttempts: 1,
		Targets:  []routes.TargetInput{{ProviderModelID: &modelID, Weight: 1, TimeoutMS: 1000}},
		Fidelity: json.RawMessage(`{"mode":"transformed"}`),
	}
	created := expectStatus(t, "create draft", client.call(t, "POST", "/api/v1/route-drafts", "", string(encoded(t, draft))), http.StatusCreated)
	mustExec(t, pool, `UPDATE olp.providers SET state='disabled' WHERE id=$1`, f.providerID)

	edited := draft
	edited.Slug = "edited"
	body := string(encoded(t, edited))
	refusal := expectStatus(t, "activate", client.call(t, "POST", created.location+"/activate", created.etag, body), http.StatusUnprocessableEntity)
	var problem struct{ Type string }
	if err := json.Unmarshal(refusal.body, &problem); err != nil || problem.Type != "https://openllmproxy.dev/problems/provider_not_active" {
		t.Errorf("expected provider_not_active, got %s (%v)", refusal.body, err)
	}
	current := expectStatus(t, "get draft", client.call(t, "GET", created.location, "", ""), http.StatusOK)
	var stored struct{ Slug string }
	if err := json.Unmarshal(current.body, &stored); err != nil || current.etag != created.etag || stored.Slug != draft.Slug {
		t.Fatalf("failed activation changed the draft: %s (%v)", current.body, err)
	}
	var revisions int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.route_revisions WHERE slug=$1`, edited.Slug).Scan(&revisions); err != nil {
		t.Fatal(err)
	}
	if revisions != 0 {
		t.Errorf("route revisions = %d, want 0", revisions)
	}
	mustExec(t, pool, `UPDATE olp.providers SET state='active' WHERE id=$1`, f.providerID)
	key := uuid.NewString()
	activate := func(input string) apiResult {
		return client.call(t, "POST", created.location+"/activate", created.etag, input, key)
	}
	expectStatus(t, "retry activation", activate(body), http.StatusOK)
	expectStatus(t, "different input cannot replay activation", activate(""), http.StatusConflict)
	var slug string
	if err := pool.QueryRow(t.Context(), `SELECT d.slug FROM olp.route_drafts d
		JOIN olp.route_revisions v ON v.id=d.based_on_revision_id AND v.slug=d.slug WHERE d.slug=$1`, edited.Slug).Scan(&slug); err != nil {
		t.Fatalf("edited draft and published revision did not match: %v", err)
	}
}

func TestRejectedPublicationRollsBackTheEntireWrite(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, _ := keyOwner(t, pool)
	client := managementHTTPAs(t, pool, owner, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		(&routes.Server{Access: server}).Register(mux)
	})
	path := "/api/v1/routing-policies/installation/" + uuid.Nil.String()
	prior := expectStatus(t, "original policy", client.call(t, "GET", path, "", ""), http.StatusOK)
	key := uuid.NewString()
	change := func() apiResult {
		return client.call(t, "PUT", path, prior.etag, `{"allowed_strategies":["weighted"]}`, key)
	}
	var before int64
	if err := pool.QueryRow(t.Context(), "SELECT sequence FROM olp.runtime_publication").Scan(&before); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, "ALTER TABLE olp.runtime_releases ADD CONSTRAINT reject_publication CHECK (false) NOT VALID")
	failure := change()
	if failure.status != http.StatusServiceUnavailable {
		t.Fatalf("published despite storage failure: %s", failure.body)
	}
	check := func(expected int64) {
		t.Helper()
		var sequence, policies, releases, audits, replays int64
		err := pool.QueryRow(t.Context(), `SELECT sequence,
			(SELECT count(*) FROM olp.routing_policies WHERE scope='installation'),
			(SELECT count(*) FROM olp.runtime_releases WHERE sequence>$2),
			(SELECT count(*) FROM olp.audit WHERE action='routing_policy.update'),
			(SELECT count(*) FROM olp.replays WHERE key=$1) FROM olp.runtime_publication`, key, before).Scan(&sequence, &policies, &releases, &audits, &replays)
		if err != nil || sequence != before+expected || policies != expected || releases != expected || audits != expected || replays != expected {
			t.Fatalf("expected %d change, sequence=%d policies=%d releases=%d audits=%d replays=%d err=%v", expected, sequence, policies, releases, audits, replays, err)
		}
	}
	check(0)
	mustExec(t, pool, "ALTER TABLE olp.runtime_releases DROP CONSTRAINT reject_publication")
	expectStatus(t, "retry", change(), http.StatusOK)
	expectStatus(t, "replay", change(), http.StatusOK)
	check(1)
}

func TestRouteTargetResolutionEdgeCases(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	client, publishedModelID := routePublicationClient(t, f)

	// Empty listings should succeed without hitting target resolution errors.
	expectStatus(t, "empty routes", client.call(t, "GET", "/api/v1/routes", "", ""), http.StatusOK)
	expectStatus(t, "empty drafts", client.call(t, "GET", "/api/v1/route-drafts", "", ""), http.StatusOK)

	// Add a model with empty capabilities in the active revision, and a model absent from r.models.
	emptyCapModelID := uuid.NewString()
	unpublishedModelID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities)
		VALUES($1,$2,'empty-cap','Empty Cap',true,'[]'),($3,$2,'unpublished','Unpublished',true,'[]')`,
		emptyCapModelID, f.providerID, unpublishedModelID)

	updatedModels := []routing.RevisionModel{
		{
			ID: publishedModelID, UpstreamModel: "model", DisplayName: "Model",
			Capabilities: []routing.RevisionCapability{{Operation: "generation", Surface: "openai", Mode: "unary", Source: "certified"}},
		},
		{
			ID: emptyCapModelID, UpstreamModel: "empty-cap", DisplayName: "Empty Cap",
			Capabilities: []routing.RevisionCapability{},
		},
	}
	mustExec(t, pool, `UPDATE olp.provider_revisions SET models=$2 WHERE provider_id=$1`, f.providerID, encoded(t, updatedModels))

	// Add a second provider with NO active revision (active_revision_id IS NULL).
	noRevProviderID := uuid.NewString()
	noRevModelID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by)
		VALUES($1,'no-rev-provider','openai','active',$2,$3,$3,$4)`,
		noRevProviderID, providerEndpoint, uuid.NewString(), f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities)
		VALUES($1,$2,'no-rev-model','No Rev Model',true,'[]')`, noRevModelID, noRevProviderID)

	// Publish two routes sharing publishedModelID to exercise deduplication across routes.
	var firstRouteID string
	for _, slug := range []string{"shared-a", "shared-b"} {
		body := string(encoded(t, routes.DraftInput{
			Slug: slug, ProjectID: &f.projectID,
			Targets:  []routes.TargetInput{{ProviderModelID: &publishedModelID}},
			Fidelity: json.RawMessage(`{"mode":"transformed"}`),
		}))
		created := expectStatus(t, "create "+slug, client.call(t, "POST", "/api/v1/routes", "", body), http.StatusCreated)
		if firstRouteID == "" {
			var r struct{ ID string }
			if err := json.Unmarshal(created.body, &r); err != nil {
				t.Fatal(err)
			}
			firstRouteID = r.ID
		}
	}

	// Create drafts referencing emptyCapModelID, unpublishedModelID, and noRevModelID.
	draftTargets := []struct {
		slug     string
		modelID  string
		wantCode string
	}{
		{"draft-empty-cap", emptyCapModelID, "capability_not_published"},
		{"draft-unpub", unpublishedModelID, "model_not_published"},
		{"draft-no-rev", noRevModelID, "model_not_published"},
	}
	for _, tc := range draftTargets {
		body := string(encoded(t, routes.DraftInput{
			Slug: tc.slug, ProjectID: &f.projectID, Operations: []string{"generation"},
			Targets:  []routes.TargetInput{{ProviderModelID: &tc.modelID}},
			Fidelity: json.RawMessage(`{"mode":"transformed"}`),
		}))
		created := expectStatus(t, "create "+tc.slug, client.call(t, "POST", "/api/v1/route-drafts", "", body), http.StatusCreated)
		refusal := expectStatus(t, "activate "+tc.slug, client.call(t, "POST", created.location+"/activate", created.etag, ""), http.StatusUnprocessableEntity)
		var prob struct{ Type string }
		if err := json.Unmarshal(refusal.body, &prob); err != nil || prob.Type != "https://openllmproxy.dev/problems/"+tc.wantCode {
			t.Errorf("activate %s returned %s (%v), want problem %s", tc.slug, refusal.body, err, tc.wantCode)
		}
	}

	// Verify GET /api/v1/routes reports available=true on both shared routes.
	routesResp := expectStatus(t, "list routes", client.call(t, "GET", "/api/v1/routes", "", ""), http.StatusOK)
	var routeList struct {
		Items []struct {
			Slug           string `json:"slug"`
			LatestRevision struct {
				Targets []struct {
					ProviderModelID string `json:"provider_model_id"`
					Available       bool   `json:"available"`
				} `json:"targets"`
			} `json:"latest_revision"`
		} `json:"items"`
	}
	if err := json.Unmarshal(routesResp.body, &routeList); err != nil || len(routeList.Items) != 2 {
		t.Fatalf("unexpected routes list %s (%v)", routesResp.body, err)
	}
	for _, item := range routeList.Items {
		if len(item.LatestRevision.Targets) != 1 || !item.LatestRevision.Targets[0].Available {
			t.Errorf("route %s target not available: %+v", item.Slug, item.LatestRevision.Targets)
		}
	}

	// Verify GET /api/v1/routes/{route_id}/revisions reports available=true.
	revsResp := expectStatus(t, "list revisions", client.call(t, "GET", "/api/v1/routes/"+firstRouteID+"/revisions", "", ""), http.StatusOK)
	var revList struct {
		Items []struct {
			Targets []struct {
				Available bool `json:"available"`
			} `json:"targets"`
		} `json:"items"`
	}
	if err := json.Unmarshal(revsResp.body, &revList); err != nil || len(revList.Items) != 1 || !revList.Items[0].Targets[0].Available {
		t.Fatalf("unexpected revisions list %s (%v)", revsResp.body, err)
	}

	// Verify GET /api/v1/route-drafts reports exact availability across both validated and edge-case drafts.
	draftsResp := expectStatus(t, "list drafts", client.call(t, "GET", "/api/v1/route-drafts", "", ""), http.StatusOK)
	var draftList struct {
		Items []struct {
			Slug    string `json:"slug"`
			Targets []struct {
				Available bool `json:"available"`
			} `json:"targets"`
		} `json:"items"`
	}
	wantDraftAvailable := map[string]bool{
		"shared-a":        true,
		"shared-b":        true,
		"draft-empty-cap": false,
		"draft-unpub":     false,
		"draft-no-rev":    false,
	}
	if err := json.Unmarshal(draftsResp.body, &draftList); err != nil || len(draftList.Items) != len(wantDraftAvailable) {
		t.Fatalf("unexpected drafts list %s (%v)", draftsResp.body, err)
	}
	for _, item := range draftList.Items {
		want, ok := wantDraftAvailable[item.Slug]
		if !ok || len(item.Targets) != 1 || item.Targets[0].Available != want {
			t.Errorf("draft %s targets=%+v, want available=%v", item.Slug, item.Targets, want)
		}
	}
}

func TestRouteBatchPublication(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	client := managementHTTPAs(t, pool, f.ownerID, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		(&routes.Server{Access: server}).Register(mux)
	})

	modelIDs := make([]string, 7)
	revModels := make([]routing.RevisionModel, 7)
	for i := range modelIDs {
		modelID := uuid.NewString()
		upstream := "model-" + string(rune('a'+i))
		model := routing.RevisionModel{
			ID: modelID, UpstreamModel: upstream, DisplayName: "Model " + upstream,
			Capabilities: []routing.RevisionCapability{{Operation: "generation", Surface: "openai", Mode: "unary", Source: "certified"}},
		}
		mustExec(t, pool, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities)
			VALUES($1,$2,$3,$4,true,$5)`, modelID, f.providerID, model.UpstreamModel, model.DisplayName, encoded(t, model.Capabilities))
		modelIDs[i] = modelID
		revModels[i] = model
	}
	revisionID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by)
		SELECT $2,id,1,name,$4,$3,'[]',etag,created_by FROM olp.providers WHERE id=$1`, f.providerID, revisionID, encoded(t, revModels), providerEndpoint)
	mustExec(t, pool, `UPDATE olp.providers SET state='active',active_revision=1,active_revision_id=$2 WHERE id=$1`, f.providerID, revisionID)

	readSequence := func() int64 {
		var seq int64
		if err := pool.QueryRow(t.Context(), "SELECT sequence FROM olp.runtime_publication").Scan(&seq); err != nil {
			t.Fatal(err)
		}
		return seq
	}

	type batchResponse struct {
		Created []struct {
			ID    string `json:"id"`
			Slug  string `json:"slug"`
			State string `json:"state"`
		} `json:"created"`
		Skipped           []routes.BatchSkippedRoute `json:"skipped"`
		RuntimeGeneration *struct {
			Sequence int64 `json:"sequence"`
		} `json:"runtime_generation"`
	}

	// 1. Publishing 5 valid models creates 5 active routes and advances runtime generation by 1.
	seqBefore := readSequence()
	fiveInputs := make([]routes.DraftInput, 5)
	for i := range 5 {
		id := modelIDs[i]
		fiveInputs[i] = routes.DraftInput{
			Slug:      "openai/model-" + string(rune('a'+i)),
			ProjectID: &f.projectID,
			Targets:   []routes.TargetInput{{ProviderModelID: &id}},
		}
	}
	batchKey := uuid.NewString()
	fiveBody := string(encoded(t, routes.BatchCreateInput{Routes: fiveInputs, ConflictPolicy: "fail"}))
	created := expectStatus(t, "batch create 5 routes", client.call(t, "POST", "/api/v1/routes/batch", "", fiveBody, batchKey), http.StatusCreated)
	var first batchResponse
	if err := json.Unmarshal(created.body, &first); err != nil {
		t.Fatalf("unmarshal batch response: %v (%s)", err, created.body)
	}
	if len(first.Created) != 5 || len(first.Skipped) != 0 || first.RuntimeGeneration == nil || first.RuntimeGeneration.Sequence != seqBefore+1 {
		t.Fatalf("unexpected 5-route batch response: %s", created.body)
	}
	if got := readSequence(); got != seqBefore+1 {
		t.Fatalf("runtime generation sequence = %d, want %d", got, seqBefore+1)
	}

	// Idempotency replay returns stored response without advancing generation.
	replayed := expectStatus(t, "replay batch create", client.call(t, "POST", "/api/v1/routes/batch", "", fiveBody, batchKey), http.StatusCreated)
	if string(replayed.body) != string(created.body) || readSequence() != seqBefore+1 {
		t.Fatalf("replay diverged: %s", replayed.body)
	}

	// 2. Duplicate slug with conflict_policy=fail returns 409 and creates zero routes.
	seqBeforeFail := readSequence()
	conflictBody := string(encoded(t, routes.BatchCreateInput{
		ConflictPolicy: "fail",
		Routes: []routes.DraftInput{
			{Slug: "openai/model-a", ProjectID: &f.projectID, Targets: []routes.TargetInput{{ProviderModelID: &modelIDs[0]}}},
			{Slug: "openai/model-f", ProjectID: &f.projectID, Targets: []routes.TargetInput{{ProviderModelID: &modelIDs[5]}}},
		},
	}))
	expectStatus(t, "batch fail on conflict", client.call(t, "POST", "/api/v1/routes/batch", "", conflictBody), http.StatusConflict)
	var existsF bool
	if err := pool.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM olp.routes WHERE slug='openai/model-f')").Scan(&existsF); err != nil {
		t.Fatal(err)
	}
	if existsF || readSequence() != seqBeforeFail {
		t.Fatalf("fail conflict policy leaked route or generation: existsF=%v seq=%d", existsF, readSequence())
	}

	// 3. Duplicate slug with conflict_policy=skip_existing creates remaining routes and reports skipped slug.
	skipBody := string(encoded(t, routes.BatchCreateInput{
		ConflictPolicy: "skip_existing",
		Routes: []routes.DraftInput{
			{Slug: "openai/model-a", ProjectID: &f.projectID, Targets: []routes.TargetInput{{ProviderModelID: &modelIDs[0]}}},
			{Slug: "openai/model-f", ProjectID: &f.projectID, Targets: []routes.TargetInput{{ProviderModelID: &modelIDs[5]}}},
			{Slug: "openai/model-g", ProjectID: &f.projectID, Targets: []routes.TargetInput{{ProviderModelID: &modelIDs[6]}}},
		},
	}))
	skippedRes := expectStatus(t, "batch skip existing", client.call(t, "POST", "/api/v1/routes/batch", "", skipBody), http.StatusCreated)
	var second batchResponse
	if err := json.Unmarshal(skippedRes.body, &second); err != nil {
		t.Fatalf("unmarshal skip_existing response: %v (%s)", err, skippedRes.body)
	}
	if len(second.Created) != 2 || len(second.Skipped) != 1 || second.Skipped[0].Slug != "openai/model-a" ||
		second.RuntimeGeneration == nil || second.RuntimeGeneration.Sequence != seqBeforeFail+1 {
		t.Fatalf("unexpected skip_existing response: %s", skippedRes.body)
	}
}
