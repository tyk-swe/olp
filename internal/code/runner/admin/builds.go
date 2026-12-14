package admin

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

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
	rows, err := a.server.Pool.Query(r.Context(), `SELECT id::text,digest,manifest,approved_at,approved_by::text,revoked_at
		FROM olp.code_plugin_builds WHERE id<$1 ORDER BY id DESC LIMIT $2`, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[build])
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(httpkit.ListPage(items, page, func(item build) string { return item.ID })), nil
}

func (a *API) approveBuild(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var manifest protocol.Manifest
	if err := httpkit.DecodeUnique(r, &manifest); err != nil {
		return httpkit.Reply{}, err
	}
	if err := manifest.Validate(); err != nil {
		return httpkit.Reply{}, err
	}
	grants := manifest.Permissions
	if grants.Origins == nil || grants.Files == nil || grants.Executables == nil {
		return httpkit.Reply{}, problem.Invalid("permissions", "List origins, files and executables. Use empty arrays for unused permissions.")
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
		var result change
		err := tx.QueryRow(r.Context(), `UPDATE olp.code_plugin_builds SET revoked_at=coalesce(revoked_at,now()) WHERE id=$1 RETURNING id::text`, id).Scan(&result.ID)
		return httpkit.OK(result), access.Event{Action: "code_plugin_build.revoke", Resource: "code_plugin_build", ID: id}, err
	})
	if err == nil {
		a.runtime.RevokeBuild(id)
	}
	return reply, err
}

func (a *API) registry(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	client := a.server.Egress.Client(10 * time.Second)
	defer client.CloseIdleConnections()
	names, err := bundle.RegistryWith(r.Context(), client)
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusServiceUnavailable, "registry_unavailable", "Could not verify the community catalog. You can still stage a local package.")
	}
	return httpkit.OK(struct {
		Packages []string `json:"packages"`
	}{names}), nil
}
