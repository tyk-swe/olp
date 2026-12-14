package admin

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type Runtime interface {
	Command(context.Context, string, protocol.Command) (protocol.Result, error)
	Revoke(runnerID, poolID string)
	RevokeBuild(buildID string)
}

type API struct {
	server  *access.Server
	runtime Runtime
}

type change struct {
	ID string `json:"id"`
}

func NewAPI(server *access.Server, runtime Runtime) *API {
	return &API{server: server, runtime: runtime}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/code/plugin-registry", a.registry)
	a.server.Route(mux, "GET /api/v1/code/plugin-builds", a.listBuilds)
	a.server.Route(mux, "POST /api/v1/code/plugin-builds", a.approveBuild)
	a.server.Route(mux, "POST /api/v1/code/plugin-builds/{id}/revoke", a.revokeBuild)
	a.server.Route(mux, "GET /api/v1/code/plugin-runners", a.listRunners)
	a.server.Route(mux, "POST /api/v1/code/plugin-runners", a.pairRunner)
	a.server.Route(mux, "POST /api/v1/code/plugin-runners/{id}/commands", a.command, access.Deadline(5*time.Minute))
	a.server.Route(mux, "POST /api/v1/code/plugin-runners/{id}/activate", a.activate)
	a.server.Route(mux, "POST /api/v1/code/plugin-runners/{id}/revoke", a.revokeRunner)
	a.registerShares(mux)
}

type build struct {
	ID         string            `json:"id"`
	Digest     string            `json:"digest"`
	Manifest   protocol.Manifest `json:"manifest"`
	ApprovedAt time.Time         `json:"approved_at"`
	ApprovedBy string            `json:"approved_by"`
	RevokedAt  *time.Time        `json:"revoked_at"`
}

func (a *API) listBuilds(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := database.QueryRows[build](r.Context(), a.server.Pool, `SELECT id::text,digest,manifest,approved_at,approved_by::text,revoked_at
		FROM olp.code_plugin_builds WHERE id<$1 ORDER BY id DESC LIMIT $2`, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}

	return httpkit.ListReplyBy(items, page, func(item build) string { return item.ID }), nil
}

func (a *API) approveBuild(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var manifest protocol.Manifest
	if err := httpkit.DecodeUnique(r, &manifest); err != nil {
		return httpkit.Reply{}, err
	}
	if err := manifest.Validate(); err != nil {
		return httpkit.Reply{}, err
	}
	digest := manifest.Digest()
	return access.Mutate(a.server, r, access.Create("code_plugin_builds", nil, digest), manifest, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		id := ids.New()
		var approved time.Time
		err := tx.QueryRow(r.Context(), `INSERT INTO olp.code_plugin_builds(id,digest,manifest,approved_by)
			VALUES ($1,$2,$3,$4) RETURNING approved_at`, id, digest, manifest, p.UserID()).Scan(&approved)
		item := build{ID: id, Digest: digest, Manifest: manifest, ApprovedBy: p.UserID(), ApprovedAt: approved}
		return httpkit.OK(item), access.Event{Action: "code_plugin_build.approve", Resource: "code_plugin_build", ID: id}, err
	})
}

func (a *API) revokeBuild(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	reply, err := access.Mutate(a.server, r, access.Row("code_plugin_builds", id), id, access.Unlocked, func(tx pgx.Tx, _ authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		var revoked string
		err := tx.QueryRow(r.Context(), `UPDATE olp.code_plugin_builds SET revoked_at=coalesce(revoked_at,now()) WHERE id=$1 RETURNING id::text`, id).Scan(&revoked)
		return changeReply("code_plugin_build", "revoke", revoked, nil, err)
	})
	if err == nil {
		a.runtime.RevokeBuild(id)
	}
	return reply, err
}

func (a *API) registry(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	client := a.server.Egress.Client(10 * time.Second)
	defer client.CloseIdleConnections()
	unavailable := problem.Fail(http.StatusServiceUnavailable, "registry_unavailable", "Could not verify the community catalog. You can still stage a local package.")
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, protocol.CommunityRegistryURL, nil)
	if err != nil {
		return httpkit.Reply{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return httpkit.Reply{}, unavailable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return httpkit.Reply{}, unavailable
	}
	names, err := protocol.ParseCommunityRegistry(resp.Body)
	if err != nil {
		return httpkit.Reply{}, unavailable
	}
	return httpkit.OK(struct {
		Packages []string `json:"packages"`
	}{names}), nil
}

func changeReply(resource, action, id string, project *string, err error) (httpkit.Reply, access.Event, error) {
	return httpkit.OK(change{ID: id}), access.Event{Action: resource + "." + action, Resource: resource, ID: id, Project: project}, err
}
