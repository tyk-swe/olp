package admin

import (
	"context"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type activation struct {
	Billing  string        `json:"billing"`
	Protocol code.Protocol `json:"protocol"`
	Models   []string      `json:"models"`
}

type activationTarget struct {
	project, provider string
	manifest          protocol.Manifest
	status            *protocol.Status
	ready, active     bool
}

func activationOwner(ctx context.Context, id string) access.Load[activationTarget] {
	return func(tx pgx.Tx, p authz.Principal) (activationTarget, error) {
		var row activationTarget
		var placement string
		err := tx.QueryRow(ctx, `SELECT r.project_id::text,r.provider,b.manifest,r.discovery,v.ready,r.profile_id IS NOT NULL,r.placement
			FROM olp.code_plugin_runners r JOIN olp.code_plugin_builds b ON b.id=r.build_id
			JOIN olp.code_plugin_authority v ON v.id=r.id
			WHERE r.id=$1 AND r.owner_id=$2 AND v.authorized AND b.revoked_at IS NULL FOR SHARE OF b`, id, p.UserID()).Scan(
			&row.project, &row.provider, &row.manifest, &row.status, &row.ready, &row.active, &placement)
		if err != nil {
			return activationTarget{}, err
		}
		return row, runnerAccess(p, row.project, placement, authz.Configure)
	}
}

func (in activation) profile(row activationTarget) (code.Adapter, error) {
	if row.active {
		return "", problem.Fail(http.StatusConflict, "runner_already_active", "This runner already has an account.")
	}
	if !row.ready || row.status == nil || !row.status.SignedIn {
		return "", problem.Fail(http.StatusConflict, "runner_not_ready", "Connect the runner and sign in before activation.")
	}
	profile, ok := adapter.RunnerID(row.manifest.Family(row.provider), in.Protocol)
	if in.Protocol == code.ProtocolGemini && in.Billing == "metered" {
		return "", problem.Invalid("billing", "Metered targets require a native client protocol. Google Gemini requires translation.")
	}
	if !ok {
		return "", problem.Invalid("protocol", "Choose a supported protocol.")
	}
	for _, id := range in.Models {
		if !slices.ContainsFunc(row.status.Models, func(model protocol.Model) bool { return model.ID == id && model.Protocol == in.Protocol }) {
			return "", problem.Invalid("models", "Choose models discovered for this protocol.")
		}
	}
	return profile, nil
}

func (a *API) activate(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in activation
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if in.Billing != "included" && in.Billing != "metered" {
		return httpkit.Reply{}, problem.Invalid("billing", "Choose included usage or metered billing for this account.")
	}
	if err := code.ValidateModels(in.Models); err != nil {
		return httpkit.Reply{}, problem.Invalid("models", err.Error())
	}
	ctx := r.Context()
	plan := access.ProjectRow("code_plugin_runners", id)
	return access.Mutate(a.server, r, plan, in, activationOwner(ctx, id), func(tx pgx.Tx, _ authz.Principal, row activationTarget) (httpkit.Reply, access.Event, error) {
		profile, err := in.profile(row)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		_, saveErr := tx.Exec(ctx, `WITH activated AS (
			UPDATE olp.code_plugin_runners SET profile_id=$2,etag=$3,billing=$6 WHERE id=$1
			RETURNING id,project_id,identity_id,name,owner_id
			)
			INSERT INTO olp.code_accounts(id,runner_id,project_id,principal,name,models,max_concurrency,etag,created_by)
			SELECT r.id,r.id,r.project_id,r.identity_id::text,r.name,$4,1,$5,r.owner_id FROM activated r`, id, profile, ids.New(), in.Models, ids.New(), in.Billing)
		return httpkit.OK(change{id}), access.Event{Action: "code_plugin_runner.activate", Resource: "code_plugin_runner", ID: id, Project: &row.project}, saveErr
	})
}
