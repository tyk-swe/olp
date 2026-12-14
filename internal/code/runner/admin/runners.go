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
)

type runner struct {
	Billing      *string          `json:"billing,omitempty"`
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	ProjectID    string           `json:"project_id"`
	OwnerID      string           `json:"owner_id"`
	BuildID      string           `json:"build_id"`
	BuildDigest  string           `json:"build_digest"`
	PackageName  string           `json:"package_name"`
	Version      string           `json:"version"`
	Provider     string           `json:"provider"`
	Placement    string           `json:"placement"`
	Online       bool             `json:"online"`
	SignedIn     bool             `json:"signed_in"`
	DiscoveredAt *time.Time       `json:"discovered_at"`
	Status       *protocol.Status `json:"status"`
	ProfileID    *string          `json:"profile_id"`
	RevokedAt    *time.Time       `json:"revoked_at"`
}

func (a *API) listRunners(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	project, err := p.ProjectFilter(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := a.server.Pool.Query(r.Context(), `SELECT CASE WHEN r.profile_id IS NOT NULL THEN r.billing END,r.id::text,r.name,r.project_id::text,r.owner_id::text,r.build_id::text,
		b.digest,b.manifest->>'name',b.manifest->>'version',r.provider,r.placement,
		r.revoked_at IS NULL AND b.revoked_at IS NULL AND r.session_id IS NOT NULL AND coalesce(r.online_until>now(),false),
		r.signed_in,r.discovered_at,r.discovery,r.profile_id,least(r.revoked_at,b.revoked_at)
		FROM olp.code_plugin_runners r JOIN olp.code_plugin_builds b ON b.id=r.build_id
		WHERE r.owner_id=$1 AND ($2 OR r.project_id=ANY($3::uuid[])) AND ($4='' OR r.project_id::text=$4)
		AND r.id<$5 ORDER BY r.id DESC LIMIT $6`, p.UserID(), p.AllProjects, p.ProjectIDs(), project, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[runner])
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(httpkit.ListPage(items, page, func(item runner) string { return item.ID })), nil
}

type pair struct {
	ProjectID string           `json:"project_id"`
	Name      string           `json:"name"`
	Pairing   protocol.Pairing `json:"pairing"`
}

func runnerAccess(p authz.Principal, project, placement string, managed authz.Operation) error {
	if placement == protocol.Managed {
		if err := p.Project(&project, authz.Change); err != nil {
			return err
		}
		return p.Authorize(managed)
	}
	if err := p.Project(&project, authz.View); err != nil {
		return err
	}
	return p.Authorize(authz.Keys)
}

func (a *API) pairRunner(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var in pair
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if !ids.Valid(in.ProjectID) {
		return httpkit.Reply{}, problem.Invalid("project_id", "Use a canonical project UUID.")
	}
	if err := problem.ValidateText("name", in.Name, 100); err != nil {
		return httpkit.Reply{}, err
	}
	load := func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		return struct{}{}, runnerAccess(p, in.ProjectID, in.Pairing.Placement, authz.ManagePlugins)
	}
	plan := access.Create("code_plugin_runners", &in.ProjectID, in.Pairing.Fingerprint)
	return access.Mutate(a.server, r, plan, in, load, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		return in.save(r.Context(), tx, p.UserID())
	})
}

func (in pair) save(ctx context.Context, tx pgx.Tx, owner string) (httpkit.Reply, access.Event, error) {
	var buildID string
	var manifest protocol.Manifest
	pairing := in.Pairing
	err := tx.QueryRow(ctx, `SELECT b.id::text,b.manifest FROM olp.code_plugin_builds b
		JOIN olp.projects p ON p.id=$2 WHERE b.digest=$1 AND b.revoked_at IS NULL FOR SHARE OF b`, pairing.BuildDigest, in.ProjectID).Scan(&buildID, &manifest)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if !pairing.Matches(manifest) {
		return httpkit.Reply{}, access.Event{}, problem.Invalid("pairing", "Use the pairing details for this approved build.")
	}
	id := ids.New()
	_, insertErr := tx.Exec(ctx, `INSERT INTO olp.code_plugin_runners
		(id,project_id,owner_id,build_id,placement,name,provider,fingerprint,settings_digest,etag)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, id, in.ProjectID, owner, buildID, pairing.Placement, in.Name, pairing.Provider, pairing.Fingerprint, pairing.SettingsDigest, ids.New())
	return httpkit.OK(change{id}), access.Event{Action: "code_plugin_runner.pair", Resource: "code_plugin_runner", ID: id, Project: &in.ProjectID}, insertErr
}

func (a *API) revokeRunner(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	load := func(tx pgx.Tx, p authz.Principal) (string, error) {
		var project, owner, placement string
		if err := tx.QueryRow(r.Context(), "SELECT project_id::text,owner_id::text,placement FROM olp.code_plugin_runners WHERE id=$1", id).Scan(&project, &owner, &placement); err != nil {
			return "", err
		}
		if owner == p.UserID() {
			return project, nil
		}
		if placement == protocol.Paired {
			return "", problem.NotFound
		}
		if err := p.Project(&project, authz.Change); err != nil {
			return "", err
		}
		return project, p.Authorize(authz.Configure)
	}
	reply, err := access.Mutate(a.server, r, access.ProjectRow("code_plugin_runners", id), id, load, func(tx pgx.Tx, _ authz.Principal, project string) (httpkit.Reply, access.Event, error) {
		_, err := tx.Exec(r.Context(), `UPDATE olp.code_plugin_runners SET revoked_at=coalesce(revoked_at,now()),etag=$2 WHERE id=$1`, id, ids.New())
		return httpkit.OK(change{id}), access.Event{Action: "code_plugin_runner.revoke", Resource: "code_plugin_runner", ID: id, Project: &project}, err
	})
	if err == nil {
		a.runtime.Revoke(id, "")
	}
	return reply, err
}
