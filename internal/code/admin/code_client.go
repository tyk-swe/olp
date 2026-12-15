package admin

import (
	"encoding/json"
	"net/http"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/client"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func (a *API) codeClientConfiguration(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var project, revision string
	var document []byte
	var paired bool
	err = a.server.Pool.QueryRow(r.Context(), `SELECT r.project_id::text,coalesce(v.id::text,''),v.document,
 EXISTS(SELECT 1 FROM jsonb_each(v.connections) c JOIN olp.code_plugin_runners runner ON runner.id::text=c.key
  CROSS JOIN jsonb_array_elements_text(v.document->'models') m(model)
  WHERE c.value->>'runner_placement'='paired' AND c.value->'runner_models' ? m.model
  AND ((runner.billing='included' AND (v.document->'paid_targets'->m.model) IS NULL)
    OR c.key=v.document->'paid_targets'->m.model->>'runner_id'
    OR c.key=v.document->'paid_fallback_targets'->m.model->>'runner_id'))
		FROM olp.code_routes r LEFT JOIN olp.code_route_revisions v ON v.id=r.latest_revision_id WHERE r.id=$1`, id).Scan(&project, &revision, &document, &paired)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Project(&project, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	if len(document) == 0 {
		return httpkit.Reply{}, problem.Fail(409, "code_route_unpublished", "Publish an enabled code-mode route first.")
	}
	var route code.Route
	if err = json.Unmarshal(document, &route); err != nil {
		return httpkit.Reply{}, err
	}
	offers, err := sessions.Offers(r.Context(), a.server.Pool, revision)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if len(offers) == 0 {
		return httpkit.Reply{}, problem.Fail(409, "code_route_unserved", "No eligible target serves this published code route.")
	}
	query := r.URL.Query()
	config, err := client.Generate(route, offers, client.Request{Paired: paired, GatewayURL: query.Get("gateway_url"), Client: query.Get("client"), Platform: query.Get("platform"), Model: query.Get("model"), PlanModel: query.Get("plan_model"), SmallModel: query.Get("small_model")})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(config, route.ETag), nil
}

func codeClientCompatibility(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var in struct {
		ProjectID string       `json:"project_id"`
		Adapter   code.Adapter `json:"adapter"`
		Models    []string     `json:"models"`
	}
	if err := httpkit.Decode(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	project, err := ids.Parse(in.ProjectID)
	if err != nil {
		return httpkit.Reply{}, problem.Invalid("project_id", "Use a valid project UUID.")
	}
	if err := p.Project(&project, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	vendor, ok := adapter.Lookup(in.Adapter)
	if !ok {
		return httpkit.Reply{}, problem.Invalid("adapter", "Use a subscription or runner adapter ID.")
	}
	if err := code.ValidateModels(in.Models); err != nil {
		return httpkit.Reply{}, problem.Invalid("models", err.Error())
	}
	return httpkit.OK(client.Compatibility(vendor, in.Models)), nil
}
