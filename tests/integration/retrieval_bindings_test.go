//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	"github.com/tyk-swe/olp/internal/retrieval"
	retrievaladmin "github.com/tyk-swe/olp/internal/retrieval/admin"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/harness"
)

func decodeRetrievalBinding(t *testing.T, body []byte) retrieval.Binding {
	t.Helper()
	var binding retrieval.Binding
	if err := json.Unmarshal(body, &binding); err != nil {
		t.Fatalf("decode binding %s: %v", body, err)
	}
	return binding
}

func decodeRetrievalPage(t *testing.T, body []byte) []retrieval.Binding {
	t.Helper()
	var page struct {
		Items []retrieval.Binding `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode list %s: %v", body, err)
	}
	return page.Items
}

func decodeRetrievalRevision(t *testing.T, body []byte) (int64, retrieval.Input) {
	t.Helper()
	var revision struct {
		Revision   int64           `json:"revision"`
		Definition retrieval.Input `json:"definition"`
	}
	if err := json.Unmarshal(body, &revision); err != nil {
		t.Fatalf("decode revision %s: %v", body, err)
	}
	return revision.Revision, revision.Definition
}

func TestRetrievalBindingHTTPLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)

	const kbResource = "KB12345678"
	const routeSlug = "kb-search"
	bedrockProvider := uuid.NewString()
	targetID := uuid.NewString()
	otherProject := uuid.NewString()
	otherKey := uuid.NewString()
	managerID := uuid.NewString()
	outsiderID := uuid.NewString()

	mustExec(t, pool, `INSERT INTO olp.providers (id,name,kind,state,configuration,etag,slots_etag,created_by,project_id)
		VALUES ($1::uuid,'bedrock-kb','bedrock','active','{}',$1::uuid,$1::uuid,$2,$3)`, bedrockProvider, f.ownerID, f.projectID)
	targetsJSON := fmt.Sprintf(`[{"id":%q,"provider_id":%q,"provider_model":%q}]`, targetID, bedrockProvider, kbResource)
	mustExec(t, pool, `INSERT INTO olp.route_drafts (id,slug,state,operations,overall_timeout_ms,max_attempts,targets,etag,created_by,project_id,fidelity)
		VALUES ($1::uuid,$2,'draft','["retrieval"]'::jsonb,5000,1,$3::jsonb,$1::uuid,$4,$5,'{"mode":"strict"}'::jsonb)`,
		uuid.NewString(), routeSlug, targetsJSON, f.ownerID, f.projectID)
	mustExec(t, pool, `INSERT INTO olp.projects (id,name,etag,created_by) VALUES ($1::uuid,'other-project',$1::uuid,$2)`, otherProject, f.ownerID)
	otherProvider := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.providers (id,name,kind,state,configuration,etag,slots_etag,created_by,project_id)
		VALUES ($1::uuid,'other-bedrock-kb','bedrock','active','{}',$1::uuid,$1::uuid,$2,$3)`, otherProvider, f.ownerID, otherProject)
	mustExec(t, pool, `INSERT INTO olp.route_drafts (id,slug,state,operations,overall_timeout_ms,max_attempts,targets,etag,created_by,project_id,fidelity)
		VALUES ($1::uuid,$2,'draft','["retrieval"]'::jsonb,5000,1,$3::jsonb,$1::uuid,$4,$5,'{"mode":"strict"}'::jsonb)`,
		uuid.NewString(), routeSlug, fmt.Sprintf(`[{"id":%q,"provider_id":%q,"provider_model":%q}]`, targetID, otherProvider, kbResource), f.ownerID, otherProject)
	mustExec(t, pool, `INSERT INTO olp.api_keys (id,lookup_id,digest,name,created_by,policy,etag,project_id)
		VALUES ($1::uuid,$1::text,decode(repeat('00',32),'hex'),'Other key',$2,'{}',$1::uuid,$3)`, otherKey, f.ownerID, otherProject)
	for _, user := range []struct{ id, project string }{{managerID, f.projectID}, {outsiderID, otherProject}} {
		mustExec(t, pool, `INSERT INTO olp.users (id,email,display_name,role,access_scope,etag)
			VALUES ($1::uuid,$1::text||'@example.test','Manager','operator','assigned',$1::uuid)`, user.id)
		mustExec(t, pool, `INSERT INTO olp.project_members (project_id,user_id,role,added_by) VALUES ($1,$2,'manager',$3)`,
			user.project, user.id, f.ownerID)
	}

	register := func(mux *http.ServeMux, a *access.Server, security managementSecurity) {
		retrievaladmin.NewAPI(a).Register(mux)
	}
	manager := managementHTTPAs(t, pool, managerID, register)
	outsider := managementHTTPAs(t, pool, outsiderID, register)
	authority := func() (string, int64) {
		t.Helper()
		var id string
		var seq int64
		if err := pool.QueryRow(ctx, `SELECT authority_id::text,authority_sequence FROM olp.installation WHERE singleton`).Scan(&id, &seq); err != nil {
			t.Fatal(err)
		}
		return id, seq
	}

	payload := func(name, project string, enabled bool, grants []string, fields retrieval.Fields) string {
		raw, err := json.Marshal(retrieval.Input{
			ProjectID: project, Name: name, Route: routeSlug, TargetID: targetID,
			Backend: "bedrock_knowledge_base", Resource: kbResource,
			Fields: fields, KeyGrants: grants, Enabled: enabled,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	expectStatus(t, "", manager.call(t, "POST", "/api/v1/retrieval-bindings", "", payload("bad-key", f.projectID, true, []string{otherKey}, retrieval.Fields{})), http.StatusUnprocessableEntity)
	expectStatus(t, "", manager.call(t, "POST", "/api/v1/retrieval-bindings", "", payload("bad-fields", f.projectID, true, []string{f.keyID}, retrieval.Fields{Text: "content"})), http.StatusUnprocessableEntity)
	expectStatus(t, "", outsider.call(t, "POST", "/api/v1/retrieval-bindings", "", payload("outsider", f.projectID, true, []string{f.keyID}, retrieval.Fields{})), http.StatusNotFound)

	const createKey = "retrieval-create-1"
	idBeforeCreate, seqBeforeCreate := authority()
	createBody := payload("Primary KB", f.projectID, false, []string{f.keyID, f.keyID}, retrieval.Fields{Metadata: map[string]string{"tenant": "tenant_id"}})
	created := expectStatus(t, "", manager.call(t, "POST", "/api/v1/retrieval-bindings", "", createBody, createKey), http.StatusCreated)
	binding := decodeRetrievalBinding(t, created.body)
	if created.location != "/api/v1/retrieval-bindings/"+binding.ID || binding.ProviderID != bedrockProvider || binding.Revision != 1 || len(binding.KeyGrants) != 1 || binding.KeyGrants[0] != f.keyID {
		t.Fatalf("unexpected created binding: loc=%q binding=%+v", created.location, binding)
	}
	if id, seq := authority(); id == idBeforeCreate || seq <= seqBeforeCreate {
		t.Fatalf("authority did not advance on create: id %s -> %s, sequence %d -> %d", idBeforeCreate, id, seqBeforeCreate, seq)
	}

	replayed := expectStatus(t, "", manager.call(t, "POST", "/api/v1/retrieval-bindings", "", createBody, createKey), http.StatusCreated)
	if replayed.etag != created.etag || decodeRetrievalBinding(t, replayed.body).ID != binding.ID {
		t.Fatalf("idempotent replay diverged: %+v vs %+v", replayed, created)
	}
	expectStatus(t, "", manager.call(t, "POST", "/api/v1/retrieval-bindings", "", payload("Different KB", f.projectID, false, []string{f.keyID}, retrieval.Fields{}), createKey), http.StatusConflict)
	expectStatus(t, "", manager.call(t, "POST", "/api/v1/retrieval-bindings", "", createBody), http.StatusConflict)

	listed := expectStatus(t, "", manager.call(t, "GET", "/api/v1/retrieval-bindings", "", ""), http.StatusOK)
	if !slices.ContainsFunc(decodeRetrievalPage(t, listed.body), func(b retrieval.Binding) bool { return b.ID == binding.ID }) {
		t.Fatalf("manager list omitted binding %s: %s", binding.ID, listed.body)
	}
	outsiderList := expectStatus(t, "", outsider.call(t, "GET", "/api/v1/retrieval-bindings", "", ""), http.StatusOK)
	if slices.ContainsFunc(decodeRetrievalPage(t, outsiderList.body), func(b retrieval.Binding) bool { return b.ID == binding.ID }) {
		t.Fatalf("outsider list exposed foreign binding: %s", outsiderList.body)
	}
	path := "/api/v1/retrieval-bindings/" + binding.ID
	got := expectStatus(t, "", manager.call(t, "GET", path, "", ""), http.StatusOK)
	if got.etag != created.etag {
		t.Fatalf("GET ETag %q != created %q", got.etag, created.etag)
	}
	expectStatus(t, "", outsider.call(t, "GET", path, "", ""), http.StatusNotFound)

	updateBody := payload("Primary KB v2", f.projectID, true, []string{f.keyID}, retrieval.Fields{Metadata: map[string]string{"tenant": "tenant_id"}})
	expectStatus(t, "", manager.call(t, "PUT", path, "", updateBody), http.StatusPreconditionRequired)
	expectStatus(t, "", manager.call(t, "PUT", path, `"`+uuid.NewString()+`"`, updateBody), http.StatusPreconditionFailed)
	toHolder := expectStatus(t, "", manager.call(t, "PUT", path, created.etag, payload("Moved", otherProject, true, nil, retrieval.Fields{})), http.StatusUnprocessableEntity)
	toNowhere := expectStatus(t, "", manager.call(t, "PUT", path, created.etag, payload("Moved", uuid.NewString(), true, nil, retrieval.Fields{})), http.StatusUnprocessableEntity)
	if !bytes.Equal(toHolder.body, toNowhere.body) {
		t.Fatalf("a refused move disclosed the named project's targets: %s vs %s", toHolder.body, toNowhere.body)
	}
	expectStatus(t, "", outsider.call(t, "PUT", path, created.etag, updateBody), http.StatusNotFound)

	const updateKey = "retrieval-update-1"
	_, seqBeforeUpdate := authority()
	updated := expectStatus(t, "", manager.call(t, "PUT", path, created.etag, updateBody, updateKey), http.StatusOK)
	bindingV2 := decodeRetrievalBinding(t, updated.body)
	if bindingV2.Revision != 2 || !bindingV2.Enabled || bindingV2.Name != "Primary KB v2" || updated.etag == created.etag {
		t.Fatalf("unexpected updated binding: etag=%q binding=%+v", updated.etag, bindingV2)
	}
	if _, seq := authority(); seq <= seqBeforeUpdate {
		t.Fatalf("authority sequence did not advance on update")
	}
	replayedUpdate := expectStatus(t, "", manager.call(t, "PUT", path, created.etag, updateBody, updateKey), http.StatusOK)
	if replayedUpdate.etag != updated.etag || decodeRetrievalBinding(t, replayedUpdate.body).RevisionID != bindingV2.RevisionID {
		t.Fatalf("idempotent update replay diverged")
	}

	rev1 := expectStatus(t, "", manager.call(t, "GET", path+"/revisions/"+binding.RevisionID, "", ""), http.StatusOK)
	rev2 := expectStatus(t, "", manager.call(t, "GET", path+"/revisions/"+bindingV2.RevisionID, "", ""), http.StatusOK)
	if n, definition := decodeRetrievalRevision(t, rev1.body); n != 1 || definition.Name != "Primary KB" {
		t.Fatalf("unexpected first revision: revision=%d definition=%+v", n, definition)
	}
	if n, definition := decodeRetrievalRevision(t, rev2.body); n != 2 || definition.Name != "Primary KB v2" {
		t.Fatalf("unexpected second revision: revision=%d definition=%+v", n, definition)
	}
	expectStatus(t, "", outsider.call(t, "GET", path+"/revisions/"+binding.RevisionID, "", ""), http.StatusNotFound)

	_, seqBeforeRetire := authority()
	expectStatus(t, "", manager.call(t, "DELETE", path, created.etag, ""), http.StatusPreconditionFailed)
	expectStatus(t, "", manager.call(t, "DELETE", path, updated.etag, ""), http.StatusNoContent)
	if _, seq := authority(); seq <= seqBeforeRetire {
		t.Fatalf("authority sequence did not advance on retire")
	}
	afterRetireList := expectStatus(t, "", manager.call(t, "GET", "/api/v1/retrieval-bindings", "", ""), http.StatusOK)
	if slices.ContainsFunc(decodeRetrievalPage(t, afterRetireList.body), func(b retrieval.Binding) bool { return b.ID == binding.ID }) {
		t.Fatalf("retired binding still returned in list: %s", afterRetireList.body)
	}
	retiredDetail := expectStatus(t, "", manager.call(t, "GET", path, "", ""), http.StatusOK)
	expectStatus(t, "", manager.call(t, "PUT", path, retiredDetail.etag, updateBody), http.StatusConflict)

	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM olp.audit WHERE resource_type='retrieval_binding' AND resource_id=$1 AND action IN ('retrieval_binding.create','retrieval_binding.update','retrieval_binding.retire')`, binding.ID).Scan(&auditCount); err != nil || auditCount != 3 {
		t.Fatalf("retrieval binding audit rows = %d, want 3 (%v)", auditCount, err)
	}
}

func TestPromotionKeepsRetrievalBindingOnPublishedTarget(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID, projectID := keyOwner(t, pool)
	const resource, addedResource, slug, providerName = "KB12345678", "KB87654321", "kb-search", "bedrock-kb"
	providerID, modelID, addedModelID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	routeID, revisionID, targetID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	mode := contract.RouteFidelityModeTransformed
	fidelity := contract.RouteFidelity{Mode: &mode}
	mustExec(t, pool, `INSERT INTO olp.providers (id,name,kind,state,configuration,etag,slots_etag,created_by,project_id)
		VALUES ($1,$2,'bedrock','active','{"kind":"bedrock","auth_mode":"default_chain","profile_id":"bedrock-knowledge-bases","profile_revision":"1","cloud_region":"us-east-1"}',$1,$1,$3,$4)`,
		providerID, providerName, ownerID, projectID)
	mustExec(t, pool, `INSERT INTO olp.provider_slots (id,provider_id,is_default,position,name,enabled,priority,weight,restrictions,limits)
		VALUES ($1,$2,true,0,'default',true,0,1,'{}','{}')`, uuid.NewString(), providerID)
	mustExec(t, pool, `INSERT INTO olp.provider_models (id,provider_id,upstream_model,display_name,enabled,capabilities)
		VALUES ($1,$2,$3,$3,true,'[]'), ($4,$2,$5,$5,true,'[]')`, modelID, providerID, resource, addedModelID, addedResource)
	targets := encoded(t, []routing.PublishedTarget{{
		ID: targetID, ProviderModelID: modelID, ProviderID: providerID, ProviderModel: resource, Weight: 1, TimeoutMS: 2000,
	}})
	mustExec(t, pool, `INSERT INTO olp.routes (id,slug,created_by,latest_revision,latest_revision_id,state,etag,project_id)
		VALUES ($1,$2,$3,1,$4,'active',$1,$5)`, routeID, slug, ownerID, revisionID, projectID)
	mustExec(t, pool, `INSERT INTO olp.route_revisions (id,route_id,revision,slug,operations,overall_timeout_ms,max_attempts,targets,source_draft_id,activated_by,routing_policy,fidelity)
		VALUES ($1,$2,1,$3,'["retrieval"]',5000,1,$4,$5,$6,'{}',$7)`,
		revisionID, routeID, slug, targets, uuid.NewString(), ownerID, encoded(t, fidelity))

	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, a *access.Server, security managementSecurity) {
		(&routes.Server{Access: a}).Register(mux)
		retrievaladmin.NewAPI(a).Register(mux)
		policy := &egress.Policy{}
		admin.NewAPI(admin.Deps{
			Access: a, Egress: policy, Secrets: security.store,
			Drafts: providers.New(providers.Deps{Access: a, Egress: policy, Secrets: security.store, Getenv: func(string) string { return "" }}),
		}).Register(mux)
	})
	const bindingPath, name, backend = "/api/v1/retrieval-bindings", "Primary KB", "bedrock_knowledge_base"
	binding := retrieval.Input{
		ProjectID: projectID, Name: name, Route: slug, TargetID: targetID, Backend: backend, Resource: resource, Enabled: true,
	}
	created := expectStatus(t, "create binding", client.call(t, "POST", bindingPath, "", string(encoded(t, binding))), http.StatusCreated)
	draft := routes.DraftInput{
		Slug: slug, ProjectID: &projectID, Operations: []string{"retrieval"}, OverallTimeoutMS: 6000, MaxAttempts: 1, Fidelity: encoded(t, fidelity),
		Targets: []routes.TargetInput{
			{ProviderModelID: &addedModelID, Weight: 1, TimeoutMS: 2000},
			{ProviderModelID: &modelID, Weight: 1, TimeoutMS: 2000},
		},
	}
	staged := expectStatus(t, "create open draft", client.call(t, "POST", "/api/v1/route-drafts", "", string(encoded(t, draft))), http.StatusCreated)
	before := expectStatus(t, "get open draft", client.call(t, "GET", staged.location, "", ""), http.StatusOK)
	var original contract.RouteDraftDetailResponse
	if err := json.Unmarshal(before.body, &original); err != nil || len(original.Targets) != 2 ||
		original.Targets[0].ProviderModel != addedResource || original.Targets[0].Id == uuid.Nil {
		t.Fatalf("open draft is missing the draft-only target: %s (%v)", before.body, err)
	}
	exported := expectStatus(t, "export configuration", client.call(t, "GET", "/api/v1/configuration/export", "", ""), http.StatusOK)
	var artifact contract.ConfigurationExportResponse
	if err := json.Unmarshal(exported.body, &artifact); err != nil {
		t.Fatal(err)
	}
	request := contract.ConfigurationPromotionRequest{Document: contract.ConfigurationDocument{
		ApiVersion: artifact.Document.ApiVersion, Pricing: artifact.Document.Pricing,
		Providers: artifact.Document.Providers, RetrievalBindings: artifact.Document.RetrievalBindings,
		Routes: []contract.ConfigurationRouteEntry{{
			Slug: slug, Project: nullable.NewNullableWithValue(projectID), Operations: draft.Operations, OverallTimeoutMs: 6000, MaxAttempts: 1,
			Fidelity: nullable.NewNullableWithValue(fidelity),
			Targets: []contract.ConfigurationRouteTarget{
				{Provider: providerName, ProviderModel: addedResource, Weight: 1, TimeoutMs: 2000},
				{Provider: providerName, ProviderModel: resource, Weight: 1, TimeoutMs: 2000},
			},
		}},
	}}
	expectStatus(t, "apply route and binding", client.call(t, "POST", "/api/v1/configuration/apply", "", string(encoded(t, request))), http.StatusOK)
	current := expectStatus(t, "get binding", client.call(t, "GET", created.location, "", ""), http.StatusOK)
	if got := decodeRetrievalBinding(t, current.body); got.TargetID != targetID || !got.Enabled {
		t.Fatalf("promoted binding has target %s and enabled=%t, want published target %s and enabled=true", got.TargetID, got.Enabled, targetID)
	}
	updated := expectStatus(t, "get promoted draft", client.call(t, "GET", staged.location, "", ""), http.StatusOK)
	var detail contract.RouteDraftDetailResponse
	if err := json.Unmarshal(updated.body, &detail); err != nil || len(detail.Targets) != 2 ||
		detail.Targets[0].ProviderModel != addedResource || detail.Targets[1].Id.String() != targetID {
		t.Fatalf("promoted draft is missing the published or draft-only target: %s (%v)", updated.body, err)
	}
	if got, want := detail.Targets[0].Id, original.Targets[0].Id; got != want {
		t.Fatalf("promoted draft-only target ID = %s, want %s", got, want)
	}
}
