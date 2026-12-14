package admin

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func (a *API) registerShares(mux *http.ServeMux) {
	a.server.Route(mux, "POST /api/v1/code/plugin-runners/{id}/personal-pools", a.personalPool)
	a.server.Route(mux, "GET /api/v1/code/plugin-shares", a.listShares)
	a.server.Route(mux, "POST /api/v1/code/plugin-shares", a.offerShare)
	a.server.Route(mux, "POST /api/v1/code/plugin-shares/{id}/approve", a.decideShare(true))
	a.server.Route(mux, "POST /api/v1/code/plugin-shares/{id}/revoke", a.decideShare(false))
}

type share struct {
	Billing     string     `json:"billing"`
	ID          string     `json:"id"`
	ProjectID   string     `json:"project_id"`
	RunnerID    string     `json:"runner_id"`
	PoolID      string     `json:"pool_id"`
	AccountName string     `json:"account_name"`
	Provider    string     `json:"provider"`
	BuildDigest string     `json:"build_digest"`
	Models      []string   `json:"models"`
	OfferedBy   string     `json:"offered_by"`
	OfferedAt   time.Time  `json:"offered_at"`
	ApprovedBy  *string    `json:"approved_by"`
	ApprovedAt  *time.Time `json:"approved_at"`
	RevokedAt   *time.Time `json:"revoked_at"`
}

func (a *API) listShares(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	project, err := p.ProjectFilter(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	managed := slices.DeleteFunc(p.ProjectIDs(), func(id string) bool { return p.Project(&id, authz.Change) != nil })
	rows, err := a.server.Pool.Query(r.Context(), `SELECT r.billing,s.id::text,s.project_id::text,s.runner_id::text,s.pool_id::text,
		a.name,r.provider,b.digest,s.models,s.offered_by::text,s.offered_at,s.approved_by::text,s.approved_at,s.revoked_at
		FROM olp.code_plugin_shares s
		JOIN olp.code_plugin_runners r ON r.id=s.runner_id AND r.project_id=s.project_id AND r.owner_id=s.offered_by
		JOIN olp.code_accounts a ON a.runner_id=r.id AND a.project_id=s.project_id
		JOIN olp.code_plugin_builds b ON b.id=r.build_id
		WHERE s.id<$1 AND ($2='' OR s.project_id::text=$2)
		AND (s.offered_by=$3 OR ($4 AND ($5 OR s.project_id=ANY($6::uuid[]))))
		ORDER BY s.id DESC LIMIT $7`, page.Before, project, p.UserID(), p.Authorize(authz.Configure) == nil, p.AllProjects, managed, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[share])
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(s share) string { return s.ID }), nil
}

type shareOffer struct {
	RunnerID string   `json:"runner_id"`
	PoolID   string   `json:"pool_id"`
	Models   []string `json:"models"`
}

func (in shareOffer) validate(ctx context.Context, tx pgx.Tx, owner string) (string, error) {
	if err := code.ValidateModels(in.Models); err != nil {
		return "", problem.Invalid("models", err.Error())
	}
	var project string
	var subset bool
	err := tx.QueryRow(ctx, `SELECT r.project_id::text,a.models ?& $4::text[] AND (r.available_models IS NULL OR r.available_models ?& $4::text[])
		FROM olp.code_plugin_authority r
		JOIN olp.code_accounts a ON a.runner_id=r.id AND a.project_id=r.project_id AND a.principal=r.identity_id::text
		JOIN olp.code_pools p ON p.project_id=r.project_id AND p.kind='shared'
		WHERE r.id=$1 AND p.id=$2 AND r.owner_id=$3 AND r.placement='paired' AND r.authorized`,
		in.RunnerID, in.PoolID, owner, in.Models).Scan(&project, &subset)
	if err != nil {
		return "", err
	}
	if !subset {
		return "", problem.Invalid("models", "Choose models available on the paired account.")
	}
	return project, nil
}

func (a *API) offerShare(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var in shareOffer
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if !ids.Valid(in.RunnerID) || !ids.Valid(in.PoolID) {
		return httpkit.Reply{}, problem.Invalid("id", "Use valid runner and pool UUIDs.")
	}
	ctx := r.Context()
	plan := access.ProjectRow("code_pools", in.PoolID).And(access.ProjectRow("code_plugin_runners", in.RunnerID))
	return access.Mutate(a.server, r, plan, in, func(tx pgx.Tx, p authz.Principal) (string, error) {
		if err := p.Authorize(authz.Keys); err != nil {
			return "", err
		}
		project, err := in.validate(ctx, tx, p.UserID())
		if err != nil {
			return "", err
		}
		return project, p.Project(&project, authz.View)
	}, func(tx pgx.Tx, p authz.Principal, project string) (httpkit.Reply, access.Event, error) {
		id := ids.New()
		_, err := tx.Exec(ctx, `INSERT INTO olp.code_plugin_shares(id,project_id,runner_id,pool_id,models,offered_by)
			VALUES($1,$2,$3,$4,$5,$6)`, id, project, in.RunnerID, in.PoolID, in.Models, p.UserID())
		return shareResult(id, project, "offer", err)
	})
}

func shareResult(id, project, action string, err error) (httpkit.Reply, access.Event, error) {
	return httpkit.OK(change{ID: id}), access.Event{Action: "code_plugin_share." + action, Resource: "code_plugin_share", ID: id, Project: &project}, err
}

type shareTarget struct {
	id, project, runner, pool string
}

func (a *API) decideShare(approve bool) access.Handler {
	return func(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
		id, err := httpkit.IDParam(r, "id")
		if err != nil {
			return httpkit.Reply{}, err
		}
		ctx := r.Context()
		var target shareTarget
		if err := a.server.Pool.QueryRow(ctx, `SELECT id::text,project_id::text,runner_id::text,pool_id::text
			FROM olp.code_plugin_shares WHERE id=$1`, id).Scan(&target.id, &target.project, &target.runner, &target.pool); err != nil {
			return httpkit.Reply{}, err
		}
		plan := access.ProjectRow("code_plugin_shares", id).And(access.ProjectRow("code_pools", target.pool)).
			And(access.Change("code_project", target.project))
		reply, err := access.Mutate(a.server, r, plan, id, target.authorize(ctx, approve), func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
			if approve {
				return shareResult(id, target.project, "approve", target.approve(ctx, tx, p.UserID()))
			}
			return shareResult(id, target.project, "revoke", target.revoke(ctx, tx, p.UserID()))
		})
		if _, applied := reply.Body.(change); err == nil && !approve && applied {
			a.runtime.Revoke(target.runner, target.pool)
		}
		return reply, err
	}
}

func (s shareTarget) authorize(ctx context.Context, approve bool) access.Load[struct{}] {
	return func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		var owner string
		var models []string
		err := tx.QueryRow(ctx, `SELECT s.offered_by::text,s.models FROM olp.code_plugin_shares s
			JOIN olp.code_plugin_runners r ON r.id=s.runner_id AND r.owner_id=s.offered_by AND r.project_id=s.project_id
			JOIN olp.code_pools p ON p.id=s.pool_id AND p.project_id=s.project_id AND p.kind='shared'
			WHERE s.id=$1 AND s.project_id=$2 AND s.runner_id=$3 AND s.pool_id=$4`, s.id, s.project, s.runner, s.pool).Scan(&owner, &models)
		if err != nil {
			return struct{}{}, err
		}
		if !approve && owner == p.UserID() {
			return struct{}{}, nil
		}
		if p.Authorize(authz.Configure) != nil || p.Project(&s.project, authz.Change) != nil {
			return struct{}{}, problem.NotFound
		}
		if !approve {
			return struct{}{}, nil
		}
		offer := shareOffer{RunnerID: s.runner, PoolID: s.pool, Models: models}
		_, validationErr := offer.validate(ctx, tx, owner)
		return struct{}{}, validationErr
	}
}

func (s shareTarget) approve(ctx context.Context, tx pgx.Tx, user string) error {
	tag, err := tx.Exec(ctx, `UPDATE olp.code_plugin_shares SET approved_at=now(),approved_by=$2
		WHERE id=$1 AND revoked_at IS NULL AND approved_at IS NULL`, s.id, user)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return problem.Fail(http.StatusConflict, "share_not_pending", "Only a pending offer can be approved.")
	}
	return s.attach(ctx, tx)
}

func (s shareTarget) attach(ctx context.Context, tx pgx.Tx) error {
	attached, err := tx.Exec(ctx, `INSERT INTO olp.code_pool_accounts(pool_id,account_id,weight)
		SELECT $1,$2,1 WHERE (SELECT count(*) FROM olp.code_pool_accounts WHERE pool_id=$1)<100`, s.pool, s.runner)
	if err != nil {
		return err
	}
	if attached.RowsAffected() == 0 {
		return problem.Invalid("pool_id", "A pool can have at most 100 accounts.")
	}
	return s.bumpPool(ctx, tx)
}

func (s shareTarget) revoke(ctx context.Context, tx pgx.Tx, user string) error {
	tag, err := tx.Exec(ctx, `UPDATE olp.code_plugin_shares SET revoked_at=now(),revoked_by=$2
		WHERE id=$1 AND revoked_at IS NULL`, s.id, user)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return problem.Fail(http.StatusConflict, "share_revoked", "This offer has already been withdrawn.")
	}
	return s.detach(ctx, tx)
}

func (s shareTarget) detach(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `DELETE FROM olp.code_pool_accounts WHERE pool_id=$1 AND account_id=$2`, s.pool, s.runner); err != nil {
		return err
	}
	return s.bumpPool(ctx, tx)
}

func (s shareTarget) bumpPool(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `UPDATE olp.code_pools SET etag=$2 WHERE id=$1`, s.pool, ids.New())
	return err
}

func (a *API) personalPool(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in struct {
		PoolID   string `json:"pool_id"`
		Attached *bool  `json:"attached"`
	}
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if !ids.Valid(in.PoolID) || in.Attached == nil {
		return httpkit.Reply{}, problem.Invalid("pool_id", "Choose a personal pool and whether to attach the account.")
	}
	ctx := r.Context()
	plan := access.ProjectRow("code_pools", in.PoolID).And(access.ProjectRow("code_plugin_runners", id))
	reply, err := access.Mutate(a.server, r, plan, in, func(tx pgx.Tx, p authz.Principal) (shareTarget, error) {
		var project string
		err := tx.QueryRow(ctx, `SELECT p.project_id::text FROM olp.code_pools p
			JOIN olp.code_accounts a ON a.project_id=p.project_id AND a.runner_id=$2
			JOIN olp.code_plugin_authority own ON own.id=a.runner_id AND own.project_id=p.project_id AND own.owner_id=p.owner_user_id
			WHERE p.id=$1 AND p.kind='personal' AND p.owner_user_id=$3 AND own.placement='paired'
			AND (NOT $4 OR (own.authorized AND own.identity_id::text=a.principal))`, in.PoolID, id, p.UserID(), *in.Attached).Scan(&project)
		if err != nil {
			return shareTarget{}, err
		}
		if err := p.Project(&project, authz.View); err != nil {
			return shareTarget{}, err
		}
		return shareTarget{project: project, pool: in.PoolID, runner: id}, p.Authorize(authz.Keys)
	}, func(tx pgx.Tx, _ authz.Principal, target shareTarget) (httpkit.Reply, access.Event, error) {
		event := access.Event{Action: "code_plugin_runner.attach", Resource: "code_plugin_runner", ID: id, Project: &target.project}
		if *in.Attached {
			return httpkit.OK(change{id}), event, target.attach(ctx, tx)
		}
		event.Action = "code_plugin_runner.detach"
		return httpkit.OK(change{id}), event, target.detach(ctx, tx)
	})
	if _, applied := reply.Body.(change); err == nil && !*in.Attached && applied {
		a.runtime.Revoke(id, in.PoolID)
	}
	return reply, err
}
