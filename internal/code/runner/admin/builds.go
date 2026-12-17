package admin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code/runner/egressproxy"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/runtime"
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
	Orchestrator *runtime.Orchestrator
	Proxy        *egressproxy.Server
	server       *access.Server
	runtime      Runtime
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
	a.registerManaged(mux)
}

type build struct {
	ID               string              `json:"id"`
	Digest           string              `json:"digest"`
	Manifest         protocol.Manifest   `json:"manifest"`
	ApprovedAt       time.Time           `json:"approved_at"`
	ApprovedBy       string              `json:"approved_by"`
	RevokedAt        *time.Time          `json:"revoked_at"`
	BundleDigest     *string             `json:"bundle_digest"`
	EgressMode       protocol.EgressMode `json:"egress_mode"`
	AllowedOrigins   []string            `json:"allowed_origins"`
	ETag             string              `json:"etag"`
	CommunityPackage *string             `json:"community_package,omitempty"`
}

func (a *API) listBuilds(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := database.QueryRows[build](r.Context(), a.server.Pool, `SELECT `+buildColumns+`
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
		return insertBuild(r.Context(), tx, p.UserID(), manifest, nil, permissions{protocol.EgressAllowlist, manifest.Permissions.Origins})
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
		if a.Proxy != nil {
			a.Proxy.InvalidateBuild(id)
		}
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
	entries, err := protocol.ParseCommunityRegistry(resp.Body)
	if err != nil {
		return httpkit.Reply{}, unavailable
	}
	return httpkit.OK(struct {
		Packages []string       `json:"packages"`
		Items    []registryItem `json:"items"`
	}{entries.Packages(), registryItems(entries)}), nil
}

func changeReply(resource, action, id string, project *string, err error) (httpkit.Reply, access.Event, error) {
	return httpkit.OK(change{ID: id}), access.Event{Action: resource + "." + action, Resource: resource, ID: id, Project: project}, err
}

const buildColumns = `id::text,digest,manifest,approved_at,approved_by::text,revoked_at,bundle_digest,egress_mode,allowed_origins,etag::text,
 (SELECT substring(j.source FROM length('community:')+1)
    FROM olp.code_plugin_stage_jobs j
   WHERE j.status='approved' AND j.source LIKE 'community:%'
     AND j.bundle_digest=code_plugin_builds.bundle_digest
     AND j.created_by=code_plugin_builds.approved_by AND j.updated_at=code_plugin_builds.approved_at)`

type permissions struct {
	Mode    protocol.EgressMode `json:"egress_mode"`
	Origins []string            `json:"allowed_origins"`
}

func readPermissions(r *http.Request) (permissions, error) {
	var in permissions
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return permissions{}, err
	}
	if err := in.Mode.Validate(); err != nil {
		return permissions{}, err
	}
	return in, protocol.ValidateOrigins(in.Origins)
}

func buildReply(row pgx.Row, action string) (httpkit.Reply, access.Event, error) {
	var b build
	err := row.Scan(&b.ID, &b.Digest, &b.Manifest, &b.ApprovedAt, &b.ApprovedBy, &b.RevokedAt, &b.BundleDigest, &b.EgressMode, &b.AllowedOrigins, &b.ETag, &b.CommunityPackage)
	return httpkit.Detail(b, b.ETag), access.Event{Action: "code_plugin_build." + action, Resource: "code_plugin_build", ID: b.ID}, err
}

func insertBuild(ctx context.Context, tx pgx.Tx, user string, m protocol.Manifest, digest *string, in permissions) (httpkit.Reply, access.Event, error) {
	reply, event, err := buildReply(tx.QueryRow(ctx, `INSERT INTO olp.code_plugin_builds(id,digest,manifest,approved_by,bundle_digest,egress_mode,allowed_origins)
 VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (digest) DO NOTHING RETURNING `+buildColumns, ids.New(), m.Digest(), m, user, digest, in.Mode, in.Origins), "approve")
	if !errors.Is(err, pgx.ErrNoRows) {
		return reply, event, err
	}
	var revoked bool
	if err := tx.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM olp.code_plugin_builds WHERE digest=$1`, m.Digest()).Scan(&revoked); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if revoked {
		return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "plugin_build_revoked", "This build was permanently revoked. Stage a different version.")
	}
	return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "plugin_build_approved", "This build is already approved. Find it under Installed.")
}

func (a *API) permissions(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	in, err := readPermissions(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if r.Header.Get("If-Match") == "" {
		return httpkit.Reply{}, problem.Fail(428, "precondition_required", "Send the current build ETag.")
	}
	reply, err := access.Mutate(a.server, r, access.Row("code_plugin_builds", id), in, access.Unlocked, func(tx pgx.Tx, _ authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		var tag string
		if err := tx.QueryRow(r.Context(), "SELECT etag::text FROM olp.code_plugin_builds WHERE id=$1 AND revoked_at IS NULL", id).Scan(&tag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := httpkit.Match(r, tag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return buildReply(tx.QueryRow(r.Context(), `UPDATE olp.code_plugin_builds SET egress_mode=$2,allowed_origins=$3,etag=$4 WHERE id=$1 RETURNING `+buildColumns, id, in.Mode, in.Origins, ids.New()), "permissions")
	})
	if err == nil && a.Proxy != nil {
		a.Proxy.InvalidateBuild(id)
	}
	return reply, err
}
