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

func TestRouteDraftRechecksDisabledProvider(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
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
		SELECT $2,id,1,name,configuration,$3,'[]',etag,created_by FROM olp.providers WHERE id=$1`, f.providerID, revisionID, encoded(t, []routing.RevisionModel{model}))
	mustExec(t, pool, `UPDATE olp.providers SET state='active',active_revision=1,active_revision_id=$2 WHERE id=$1`, f.providerID, revisionID)

	draft := routes.DraftInput{
		Slug: "chat", ProjectID: &f.projectID, Operations: []string{"generation"}, OverallTimeoutMS: 1000, MaxAttempts: 1,
		Targets:  []routes.TargetInput{{ProviderModelID: &modelID, Weight: 1, TimeoutMS: 1000}},
		Fidelity: json.RawMessage(`{"mode":"transformed"}`),
	}
	created := expectStatus(t, "create draft", client.call(t, "POST", "/api/v1/route-drafts", "", string(encoded(t, draft))), http.StatusCreated)
	validated := expectStatus(t, "validate with active provider", client.call(t, "POST", created.location+"/validate", created.etag, ""), http.StatusOK)
	mustExec(t, pool, `UPDATE olp.providers SET state='disabled' WHERE id=$1`, f.providerID)

	for _, action := range []string{"validate", "activate"} {
		t.Run(action, func(t *testing.T) {
			refusal := expectStatus(t, action, client.call(t, "POST", created.location+"/"+action, validated.etag, ""), http.StatusUnprocessableEntity)
			var problem struct{ Type string }
			if err := json.Unmarshal(refusal.body, &problem); err != nil || problem.Type != "https://openllmproxy.dev/problems/provider_not_active" {
				t.Errorf("expected provider_not_active, got %s (%v)", refusal.body, err)
			}
			current := expectStatus(t, "get draft", client.call(t, "GET", created.location, "", ""), http.StatusOK)
			if current.etag != validated.etag {
				t.Errorf("draft ETag = %q, want %q", current.etag, validated.etag)
			}
			var revisions int
			if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.route_revisions WHERE slug=$1`, draft.Slug).Scan(&revisions); err != nil {
				t.Fatal(err)
			}
			if revisions != 0 {
				t.Errorf("route revisions = %d, want 0", revisions)
			}
		})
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

func TestTemplateReapplicationRespectsEditedDraftTargets(t *testing.T) {
	t.Parallel()
	for _, edit := range []string{"target already added", "draft renamed"} {
		t.Run(edit, func(t *testing.T) {
			t.Parallel()
			pool, _ := harness.Database(t)
			f := newUsageFixture(t, pool)
			client := managementHTTPAs(t, pool, f.ownerID, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
				(&routes.Server{Access: server}).Register(mux)
			})
			models := []routing.RevisionModel{}
			for _, name := range []string{"first", "second"} {
				model := routing.RevisionModel{ID: uuid.NewString(), UpstreamModel: name, DisplayName: name,
					Capabilities: []routing.RevisionCapability{{Operation: "generation", Surface: "openai", Mode: "unary", Source: "certified"}}}
				mustExec(t, pool, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities)
					VALUES($1,$2,$3,$3,true,$4)`, model.ID, f.providerID, name, encoded(t, model.Capabilities))
				models = append(models, model)
			}
			activate := func(count int) {
				id := uuid.NewString()
				mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by)
					SELECT $2,id,$3,name,'{"options":{"models":{"first":{"canonical_model":"chat"},"second":{"canonical_model":"chat"}}}}',$4,'[]',etag,created_by FROM olp.providers WHERE id=$1`, f.providerID, id, count, encoded(t, models[:count]))
				mustExec(t, pool, `UPDATE olp.providers SET state='active',active_revision=$2,active_revision_id=$3 WHERE id=$1`, f.providerID, count, id)
			}
			activate(1)
			input := routes.TemplateInput{Name: "chat", ProjectID: &f.projectID, ProviderSelector: "provider:" + f.providerID,
				ModelFilter: "*", SlugPattern: "{model}", OverallTimeoutMS: 1000, MaxAttempts: 1}
			template := expectStatus(t, "create template", client.call(t, "POST", "/api/v1/route-templates", "", string(encoded(t, input))), http.StatusCreated)
			apply := func() apiResult {
				return expectStatus(t, "apply template", client.call(t, "POST", template.location+"/apply", "", ""), http.StatusOK)
			}
			var placed struct{ Results []routes.TemplateResult }
			if err := json.Unmarshal(apply().body, &placed); err != nil || len(placed.Results) != 1 || placed.Results[0].DraftID == nil {
				t.Fatalf("initial placement %+v, error %v", placed, err)
			}
			path := "/api/v1/route-drafts/" + *placed.Results[0].DraftID
			created := expectStatus(t, "get draft", client.call(t, "GET", path, "", ""), http.StatusOK)
			draft := routes.DraftInput{Slug: "chat", Targets: []routes.TargetInput{{ProviderModelID: &models[0].ID}}}
			if edit == "draft renamed" {
				draft.Slug = "renamed"
			} else {
				draft.Targets = append(draft.Targets, routes.TargetInput{ProviderModelID: &models[1].ID})
			}
			edited := expectStatus(t, "edit draft", client.call(t, "PUT", path, created.etag, string(encoded(t, draft))), http.StatusOK)
			activate(2)
			apply()
			after := expectStatus(t, "get edited draft", client.call(t, "GET", path, "", ""), http.StatusOK)
			var result struct{ Targets []routes.TargetInput }
			if err := json.Unmarshal(after.body, &result); err != nil || len(result.Targets) != len(draft.Targets) || after.etag != edited.etag {
				t.Fatalf("reapplying the template changed the edited draft to %d targets, want %d, error %v", len(result.Targets), len(draft.Targets), err)
			}
		})
	}
}

func TestConcurrentTemplateNamesConflictAcrossProjects(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, first := keyOwner(t, pool)
	_, second := keyOwner(t, pool)
	client := managementHTTPAs(t, pool, owner, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		(&routes.Server{Access: server}).Register(mux)
	})
	body := func(project, name string) string {
		return string(encoded(t, routes.TemplateInput{
			Name: name, ProjectID: &project, ProviderSelector: "provider:" + uuid.NewString(),
			ModelFilter: "*", SlugPattern: "template-{model}", OverallTimeoutMS: 1000, MaxAttempts: 1,
		}))
	}
	const templates = "/api/v1/route-templates"
	existing := expectStatus(t, "template", client.call(t, "POST", templates, "", body(second, "original")), http.StatusCreated)
	gate, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(t.Context()) }()
	if _, err := gate.Exec(t.Context(), "LOCK TABLE olp.route_templates IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	created := asyncWrite(t.Context(), client, "POST", templates, "", body(first, "global"))
	waitForWriters(t, pool, gate, 1)
	competing := asyncWrite(t.Context(), client, "POST", templates, "", body(second, "global"))
	renamed := asyncWrite(t.Context(), client, "PUT", existing.location, existing.etag, body(second, "global"))
	waitForWriters(t, pool, gate, 3)
	if err := gate.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "first create", <-created, http.StatusCreated)
	for _, result := range []apiResult{<-competing, <-renamed} {
		var problem struct{ Type string }
		if result.status != http.StatusConflict || json.Unmarshal(result.body, &problem) != nil || problem.Type != "https://openllmproxy.dev/problems/route_template_name_taken" {
			t.Fatalf("duplicate template = %d %s, want route_template_name_taken", result.status, result.body)
		}
	}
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
