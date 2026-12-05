//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/routes"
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
