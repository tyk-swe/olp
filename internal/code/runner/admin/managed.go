package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/runtime"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

func (a *API) registerManaged(mux *http.ServeMux) {
	deadline := access.Deadline(5 * time.Minute)
	a.server.Route(mux, "GET /api/v1/code/plugin-runtime", a.runtimeInfo)
	a.server.Route(mux, "POST /api/v1/code/plugin-stage-jobs", a.stage, access.MaxBody(2*bundles.MaxCompressed), deadline)
	a.server.Route(mux, "GET /api/v1/code/plugin-stage-jobs/{id}", a.getStage)
	a.server.Route(mux, "POST /api/v1/code/plugin-stage-jobs/{id}/approve", a.approveStage)
	a.server.Route(mux, "PATCH /api/v1/code/plugin-builds/{id}/permissions", a.permissions)
	a.server.Route(mux, "POST /api/v1/code/plugin-runners/managed", a.managed, deadline)
	a.server.Route(mux, "POST /api/v1/code/plugin-runners/{id}/lifecycle", a.lifecycle, deadline)
	a.server.Route(mux, "POST /api/v1/code/plugin-runners/{id}/upgrade", a.upgrade, deadline)
	a.server.Route(mux, "GET /api/v1/code/plugin-runners/{id}/logs", a.logs)
	a.server.Stream(mux, "GET /api/v1/code/plugin-runners/{id}/events", a.events, deadline)
	a.server.Route(mux, "POST /api/v1/code/plugin-connect-tokens", a.connectToken)
}

type runnerInput struct {
	ProjectID string `json:"project_id"`
	BuildID   string `json:"build_id"`
	Provider  string `json:"provider"`
	Name      string `json:"name"`
}

func (in runnerInput) validate() error {
	if !ids.Valid(in.ProjectID) {
		return problem.Invalid("project_id", "Select a project.")
	}
	if !ids.Valid(in.BuildID) {
		return problem.Invalid("build_id", "Select an approved build.")
	}
	return problem.ValidateText("name", in.Name, 100)
}

func (in runnerInput) load(ctx context.Context, placement string) access.Load[struct{}] {
	return func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		if err := runnerAccess(p, in.ProjectID, placement, authz.ManagePlugins); err != nil {
			return struct{}{}, err
		}
		var m protocol.Manifest
		var mode protocol.EgressMode
		var bundled bool
		err := tx.QueryRow(ctx, `SELECT manifest,egress_mode,bundle_digest IS NOT NULL FROM olp.code_plugin_builds WHERE id=$1 AND revoked_at IS NULL FOR SHARE`, in.BuildID).Scan(&m, &mode, &bundled)
		if err != nil {
			return struct{}{}, err
		}
		if !slices.Contains(m.Providers, in.Provider) {
			return struct{}{}, problem.Invalid("provider", "Choose a provider exported by the build.")
		}
		if placement == protocol.Paired && mode == protocol.EgressPublicHTTPS {
			return struct{}{}, problem.Invalid("build_id", "Local pairing requires an explicit origin allowlist. Switch the build to Strict allowlist or launch it as a managed container.")
		}
		if placement == protocol.Managed && !bundled {
			return struct{}{}, problem.Invalid("build_id", "Choose a staged build.")
		}
		return struct{}{}, nil
	}
}

func (a *API) connectToken(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var in runnerInput
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if err := in.validate(); err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.Named("code_plugin_connect_tokens", &in.ProjectID, in.Name)
	return access.Mutate(a.server, r, plan, in, in.load(r.Context(), protocol.Paired), func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		id, code := ids.New(), runtime.Token()
		var expires time.Time
		err := tx.QueryRow(r.Context(), `INSERT INTO olp.code_plugin_connect_tokens(id,project_id,owner_id,build_id,provider,name,token_hash,expires_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,now()+interval '10 minutes') RETURNING expires_at`, id, in.ProjectID, p.UserID(), in.BuildID, in.Provider, in.Name, protocol.Digest([]byte(code))).Scan(&expires)
		return httpkit.OK(struct {
			Code    string    `json:"code"`
			Expires time.Time `json:"expires_at"`
		}{code, expires}), access.Event{Action: "code_plugin_connect_token.create", Resource: "code_plugin_connect_token", ID: id, Project: &in.ProjectID}, err
	})
}

type options map[string]json.RawMessage

func (a *API) managed(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var in struct {
		runnerInput
		Options options `json:"options"`
	}
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if err := in.validate(); err != nil {
		return httpkit.Reply{}, err
	}
	if !a.Orchestrator.Enabled() {
		return httpkit.Reply{}, runtime.ErrDisabled
	}
	plan := access.Named("code_plugin_runners", &in.ProjectID, in.Name)
	reply, err := access.Mutate(a.server, r, plan, in, in.load(r.Context(), protocol.Managed), func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		id := ids.New()
		_, err := tx.Exec(r.Context(), `INSERT INTO olp.code_plugin_runners
 (id,project_id,owner_id,build_id,provider,name,placement,execution_mode,fingerprint,etag,options,settings_digest,runtime_state,last_active_at)
 SELECT $1,$2,$3,$4,$5,$6,'managed','container',$7,$8,opts,encode(sha256(convert_to(opts::text,'UTF8')),'hex'),'starting',now()
 FROM (SELECT coalesce($9::jsonb,'{}'::jsonb) AS opts) settings`, id, in.ProjectID, p.UserID(), in.BuildID, in.Provider, in.Name, protocol.Digest([]byte(runtime.Token())), ids.New(), in.Options)
		return changeReply("code_plugin_runner", "create", id, &in.ProjectID, err)
	})
	if item, fresh := reply.Body.(change); err == nil && fresh {
		return reply, a.Orchestrator.Start(r.Context(), item.ID)
	}
	return reply, err
}

func managedOwner(ctx context.Context, id string) access.Load[string] {
	return func(tx pgx.Tx, p authz.Principal) (string, error) {
		var project string
		err := tx.QueryRow(ctx, `SELECT project_id::text FROM olp.code_plugin_runners WHERE id=$1 AND owner_id=$2
 AND execution_mode='container' AND placement='managed' AND revoked_at IS NULL`, id, p.UserID()).Scan(&project)
		if err != nil {
			return "", err
		}
		return project, runnerAccess(p, project, protocol.Managed, authz.ManagePlugins)
	}
}

func (a *API) lifecycle(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in struct {
		Action string `json:"action"`
	}
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	actions := map[string]func(context.Context, string) error{"start": a.Orchestrator.Start, "stop": a.Orchestrator.Stop, "restart": a.Orchestrator.Restart}
	run := actions[in.Action]
	if run == nil {
		return httpkit.Reply{}, problem.Invalid("action", "Choose start, stop or restart.")
	}
	plan, load := access.ProjectRow("code_plugin_runners", id), managedOwner(r.Context(), id)
	_, stored, err := access.Preflight(a.server, r, plan, in, load)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if stored != nil {
		return *stored, nil
	}
	if err := run(r.Context(), id); err != nil {
		return httpkit.Reply{}, err
	}
	if a.Proxy != nil {
		a.Proxy.InvalidateRunner(id)
	}
	return access.Mutate(a.server, r, plan, in, load, func(_ pgx.Tx, _ authz.Principal, project string) (httpkit.Reply, access.Event, error) {
		return changeReply("code_plugin_runner", in.Action, id, &project, nil)
	})
}

type upgrade struct {
	BuildID string  `json:"build_id"`
	Options options `json:"options"`
}

type affectedRoute struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
}

type upgradeResult struct {
	ID                string          `json:"id"`
	RepublishRequired bool            `json:"republish_required"`
	AffectedRoutes    []affectedRoute `json:"affected_routes"`
}

func (a *API) upgrade(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in upgrade
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if in.BuildID == "" && in.Options == nil || in.BuildID != "" && !ids.Valid(in.BuildID) {
		return httpkit.Reply{}, problem.Invalid("build_id", "Choose a newer build or supply options.")
	}
	if !a.Orchestrator.Enabled() {
		return httpkit.Reply{}, runtime.ErrDisabled
	}
	reply, err := access.Mutate(a.server, r, access.ProjectRow("code_plugin_runners", id), in, managedOwner(r.Context(), id), func(tx pgx.Tx, _ authz.Principal, project string) (httpkit.Reply, access.Event, error) {
		routes, err := database.QueryRowsFunc(r.Context(), tx, pgx.RowToStructByPos[affectedRoute], `SELECT r.id::text,r.slug
 FROM olp.code_routes r JOIN olp.code_route_revisions v ON v.id=r.latest_revision_id
 WHERE r.project_id=$1 AND v.connections ? $2
 ORDER BY r.slug,r.id::text`, project, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		event := access.Event{Action: "code_plugin_runner.upgrade", Resource: "code_plugin_runner", ID: id, Project: &project}
		return httpkit.OK(upgradeResult{id, len(routes) > 0, routes}), event, in.apply(r.Context(), tx, id)
	})
	if _, fresh := reply.Body.(upgradeResult); err == nil && fresh {
		if a.Proxy != nil {
			a.Proxy.InvalidateRunner(id)
		}
		a.runtime.Revoke(id, "")
		return reply, a.Orchestrator.Restart(r.Context(), id)
	}
	return reply, err
}

func (in upgrade) apply(ctx context.Context, tx pgx.Tx, id string) error {
	var current, next protocol.Manifest
	var provider, buildID string
	var newer bool
	err := tx.QueryRow(ctx, `SELECT r.provider,b.manifest,n.manifest,n.id::text,n.approved_at>b.approved_at FROM olp.code_plugin_runners r
 JOIN olp.code_plugin_builds b ON b.id=r.build_id
 JOIN olp.code_plugin_builds n ON n.id=coalesce(nullif($2,'')::uuid,b.id)
 WHERE r.id=$1 AND n.revoked_at IS NULL AND n.bundle_digest IS NOT NULL
 FOR SHARE OF n`, id, in.BuildID).Scan(&provider, &current, &next, &buildID, &newer)
	if err != nil {
		return err
	}
	if in.BuildID != "" && !newer && (in.Options == nil || current.Digest() != next.Digest()) {
		return problem.Invalid("build_id", "Choose a newer approved build.")
	}
	if !slices.Contains(next.Providers, provider) || current.Family(provider) != next.Family(provider) {
		return problem.Invalid("build_id", "Choose a build for the same provider family.")
	}
	_, err = tx.Exec(ctx, `UPDATE olp.code_plugin_runners SET build_id=$2,options=coalesce($3::jsonb,options),
 settings_digest=encode(sha256(convert_to(coalesce($3::jsonb,options)::text,'UTF8')),'hex'),
 etag=$4,fingerprint=$5,session_id=NULL,online_until=NULL,desired_state='running',runtime_state='starting',last_active_at=now()
 WHERE id=$1`, id, buildID, in.Options, ids.New(), protocol.Digest([]byte(runtime.Token())))
	return err
}
