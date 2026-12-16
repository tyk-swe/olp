//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/promotion/admin"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestRouteListNamesTheCurrentProviderOfEveryRoute(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID, projectID := keyOwner(t, pool)
	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		(&routes.Server{Access: server}).Register(mux)
	})
	current := map[string]string{"chat": "current-chat", "search": "current-search"}
	for slug, provider := range current {
		providerID, modelID, routeID, revisionID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by,project_id)
			VALUES($1::uuid,$2,'anthropic','active','{}',$1::uuid,$1::uuid,$3,$4)`, providerID, provider, ownerID, projectID)
		mustExec(t, pool, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities)
			VALUES($1,$2,'model','Model',true,'[]')`, modelID, providerID)
		targets := fmt.Sprintf(`[{"id":%q,"provider_model_id":%q,"provider_id":%q,"provider_name":"former-%s","provider_model":"model","priority":0,"weight":1,"timeout_ms":1000,"position":0}]`, uuid.NewString(), modelID, providerID, slug)
		mustExec(t, pool, `INSERT INTO olp.routes(id,slug,created_by,latest_revision,latest_revision_id,state,etag,project_id)
			VALUES($1::uuid,$2,$3,1,$4,'active',$1::uuid,$5)`, routeID, slug, ownerID, revisionID, projectID)
		mustExec(t, pool, `INSERT INTO olp.route_revisions(id,route_id,revision,slug,operations,overall_timeout_ms,max_attempts,targets,source_draft_id,activated_by,routing_policy,fidelity)
			VALUES($1,$2,1,$3,'[]',1000,1,$4,$5,$6,'{}','{"mode":"strict"}')`, revisionID, routeID, slug, targets, uuid.NewString(), ownerID)
	}
	reply := expectStatus(t, "list routes", client.call(t, "GET", "/api/v1/routes", "", ""), http.StatusOK)
	var page struct {
		Items []struct {
			Slug   string `json:"slug"`
			Latest struct {
				Targets []struct {
					ProviderName string `json:"provider_name"`
				} `json:"targets"`
			} `json:"latest_revision"`
		} `json:"items"`
	}
	if err := json.Unmarshal(reply.body, &page); err != nil {
		t.Fatal(err)
	}
	listed := map[string]string{}
	for _, route := range page.Items {
		if len(route.Latest.Targets) != 1 {
			t.Fatalf("route %s targets = %+v, want one", route.Slug, route.Latest.Targets)
		}
		listed[route.Slug] = route.Latest.Targets[0].ProviderName
	}
	if !maps.Equal(listed, current) {
		t.Errorf("listed provider names = %v, want %v", listed, current)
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
		Slug: input.Slug, Fidelity: input.Fidelity,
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
		!routes.SamePolicy(&second.Latest.Policy, &policy) || len(second.Latest.Targets) != 1 ||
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

func TestProviderDeletionIgnoresOnlyPublishedDraftSnapshots(t *testing.T) {
	t.Parallel()
	env := newProviderAPITestEnv(t, nil)
	provider, draft, routeID, revID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	targets := fmt.Sprintf(`[{"provider_id":%q}]`, provider)
	mustExec(t, env.pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by)
		VALUES($1,'former','openai_compatible','disabled',$2,$1,$1,$3)`, provider, providerEndpoint, env.ownerID)
	mustExec(t, env.pool, `INSERT INTO olp.route_drafts(id,slug,state,operations,overall_timeout_ms,max_attempts,targets,etag,created_by,fidelity)
		VALUES($1,'chat','validated','["generation"]',1000,1,$2,$1,$3,'{"mode":"strict"}')`, draft, targets, env.ownerID)
	remove := func() apiResult {
		return env.call(t, "DELETE", "/api/v1/providers/"+provider, "", provider, uuid.NewString())
	}
	expectStatus(t, "validated but unpublished", remove(), http.StatusConflict)
	mustExec(t, env.pool, `INSERT INTO olp.routes(id,slug,state,latest_revision,latest_revision_id,etag,created_by,retired_at,retired_by)
		VALUES($1,'chat','retired',1,$2,$1,$3,now(),$3)`, routeID, revID, env.ownerID)
	mustExec(t, env.pool, `INSERT INTO olp.route_revisions(id,route_id,revision,slug,operations,overall_timeout_ms,max_attempts,targets,source_draft_id,activated_by,routing_policy,fidelity,behavior)
		VALUES($1,$2,1,'chat','["generation"]',1000,1,'[]',$3,$4,'{}','{"mode":"strict"}','{}')`, revID, routeID, draft, env.ownerID)
	mustExec(t, env.pool, `UPDATE olp.route_drafts SET based_on_revision_id=$2,state='validated' WHERE id=$1`, draft, revID)
	expectStatus(t, "validated draft with unpublished target edits", remove(), http.StatusConflict)
	mustExec(t, env.pool, `UPDATE olp.route_revisions SET targets=$2 WHERE id=$1`, revID, targets)
	mustExec(t, env.pool, `UPDATE olp.route_drafts SET state='draft' WHERE id=$1`, draft)
	expectStatus(t, "unpublished draft state", remove(), http.StatusConflict)
	mustExec(t, env.pool, `UPDATE olp.route_drafts SET state='validated' WHERE id=$1`, draft)
	expectStatus(t, "only historical snapshot remains", remove(), http.StatusNoContent)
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

func TestRouteDraftCannotTargetAProviderBeingDeleted(t *testing.T) {
	t.Parallel()
	env := newProviderAPITestEnv(t, nil)
	provider, model := uuid.NewString(), uuid.NewString()
	mustExec(t, env.pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by)
		VALUES($1,'retiring','openai_compatible','draft',$2,$1,$1,$3)`, provider, providerEndpoint, env.ownerID)
	mustExec(t, env.pool, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities)
		VALUES($1,$2,'model','Model',true,'[]')`, model, provider)
	client := managementHTTPAs(t, env.pool, env.ownerID, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		(&routes.Server{Access: server}).Register(mux)
	})
	held := blockedRow(t, env.pool, "SELECT id FROM olp.provider_models WHERE id=$1 FOR UPDATE", model)
	deleted := asyncWrite(t.Context(), env.client, "DELETE", "/api/v1/providers/"+provider, `"`+provider+`"`, "")
	waitForWriters(t, env.pool, held, 1)
	draft := func(slug string, target routes.TargetInput) <-chan apiResult {
		input := routes.DraftInput{Slug: slug, OverallTimeoutMS: 1000, MaxAttempts: 1, Targets: []routes.TargetInput{target}}
		return asyncWrite(t.Context(), client, "POST", "/api/v1/route-drafts", "", string(encoded(t, input)))
	}
	byModel := draft("by-model", routes.TargetInput{ProviderModelID: &model, Weight: 1, TimeoutMS: 1000})
	byProvider := draft("by-provider", routes.TargetInput{ProviderID: &provider, ProviderModel: new("model"), Weight: 1, TimeoutMS: 1000})
	waitForWriters(t, env.pool, held, 3)
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "delete provider", <-deleted, http.StatusNoContent)
	expectStatus(t, "target by model ID", <-byModel, http.StatusUnprocessableEntity)
	expectStatus(t, "target by provider and name", <-byProvider, http.StatusUnprocessableEntity)
}
