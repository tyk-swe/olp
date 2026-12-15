package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type runner struct {
	Billing        *string                       `json:"billing,omitempty"`
	ID             string                        `json:"id"`
	Name           string                        `json:"name"`
	ProjectID      string                        `json:"project_id"`
	OwnerID        string                        `json:"owner_id"`
	BuildID        string                        `json:"build_id"`
	BuildDigest    string                        `json:"build_digest"`
	PackageName    string                        `json:"package_name"`
	Version        string                        `json:"version"`
	Provider       string                        `json:"provider"`
	Placement      string                        `json:"placement"`
	Online         bool                          `json:"online"`
	SignedIn       bool                          `json:"signed_in"`
	DiscoveredAt   *time.Time                    `json:"discovered_at"`
	Status         *protocol.Status              `json:"status"`
	ProfileID      *string                       `json:"profile_id"`
	RevokedAt      *time.Time                    `json:"revoked_at"`
	ExecutionMode  protocol.ExecutionMode        `json:"execution_mode"`
	RuntimeState   protocol.RuntimeState         `json:"runtime_state"`
	DesiredState   protocol.DesiredState         `json:"desired_state"`
	LastActiveAt   *time.Time                    `json:"last_active_at"`
	LastError      *string                       `json:"last_error"`
	EgressMode     protocol.EgressMode           `json:"egress_mode"`
	AllowedOrigins []string                      `json:"allowed_origins"`
	BlockedOrigins []protocol.BlockedOriginEvent `json:"blocked_origins" db:"-"`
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
	items, err := database.QueryRows[runner](r.Context(), a.server.Pool, `SELECT CASE WHEN r.profile_id IS NOT NULL THEN r.billing END,r.id::text,r.name,r.project_id::text,r.owner_id::text,r.build_id::text,
		b.digest,b.manifest->>'name',b.manifest->>'version',r.provider,r.placement,
		r.revoked_at IS NULL AND b.revoked_at IS NULL AND v.online,
		r.signed_in,r.discovered_at,r.discovery,r.profile_id,least(r.revoked_at,b.revoked_at),
 r.execution_mode,r.runtime_state,r.desired_state,r.last_active_at,r.last_error,b.egress_mode,b.allowed_origins
		FROM olp.code_plugin_runners r JOIN olp.code_plugin_builds b ON b.id=r.build_id
		JOIN olp.code_plugin_authority v ON v.id=r.id
		WHERE r.owner_id=$1 AND ($2 OR r.project_id=ANY($3::uuid[])) AND ($4='' OR r.project_id::text=$4)
		AND r.id<$5 ORDER BY r.id DESC LIMIT $6`, p.UserID(), p.AllProjects, p.ProjectIDs(), project, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}

	for i, item := range items {
		items[i].BlockedOrigins = a.blocked(r.Context(), item.ID)
	}
	return httpkit.ListReplyBy(items, page, func(item runner) string { return item.ID }), nil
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
	return changeReply("code_plugin_runner", "pair", id, &in.ProjectID, insertErr)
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
		return changeReply("code_plugin_runner", "revoke", id, &project, err)
	})
	if err == nil {
		a.runtime.Revoke(id, "")
		if a.Proxy != nil {
			a.Proxy.InvalidateRunner(id)
		}
	}
	return reply, err
}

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
	plan, err := a.runnerChange(ctx, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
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
		return changeReply("code_plugin_runner", "activate", id, &row.project, saveErr)
	})
}

type commandTarget struct {
	project, placement  string
	established, online bool
}

func commandOwner(ctx context.Context, id string) access.Load[commandTarget] {
	return func(tx pgx.Tx, p authz.Principal) (commandTarget, error) {
		var target commandTarget
		err := tx.QueryRow(ctx, `SELECT r.project_id::text,r.placement,r.identity_id IS NOT NULL,
			v.online OR (r.execution_mode='container' AND r.desired_state<>'stopped')
 FROM olp.code_plugin_runners r JOIN olp.code_plugin_builds b ON b.id=r.build_id
			JOIN olp.code_plugin_authority v ON v.id=r.id
			WHERE r.id=$1 AND r.owner_id=$2 AND r.revoked_at IS NULL AND b.revoked_at IS NULL FOR SHARE OF b`, id, p.UserID()).Scan(&target.project, &target.placement, &target.established, &target.online)
		if err != nil {
			return commandTarget{}, err
		}
		return target, p.Project(&target.project, authz.View)
	}
}

func (t commandTarget) allow(in protocol.Command) error {
	if in.Kind != protocol.KindAnswer && in.Answer != "" {
		return problem.Invalid("answer", "Only send an answer for an active prompt.")
	}
	switch in.Kind {
	case protocol.KindStart, protocol.KindAnswer, protocol.KindCancel:
		if t.placement == protocol.Paired {
			return problem.Invalid("kind", "Sign in locally on the paired runner.")
		}
		if t.established {
			return problem.Invalid("kind", "Pair a new runner to change accounts.")
		}
	case protocol.KindInspect, protocol.KindRefresh, protocol.KindUsage, protocol.KindCheckin, protocol.KindAction, protocol.KindRenew:
	default:
		return problem.Invalid("kind", "Choose a supported runner command.")
	}
	if !t.online {
		return problem.Fail(http.StatusConflict, "runner_offline", "Connect the runner before sending commands.")
	}
	return nil
}

func (a *API) command(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in protocol.Command
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.ProjectRow("code_plugin_runners", id)
	load := commandOwner(r.Context(), id)
	target, stored, err := access.Preflight(a.server, r, plan, in, load)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if stored != nil {
		return *stored, nil
	}
	if err := target.allow(in); err != nil {
		return httpkit.Reply{}, err
	}
	result, upstreamErr := a.runtime.Command(r.Context(), id, in)
	if refusal, ok := errors.AsType[*problem.Problem](upstreamErr); ok {
		return httpkit.Reply{}, refusal
	}
	if upstreamErr != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "runner_command_failed", "The runner could not complete the command. Check its connection and sign-in status.")
	}
	return access.Mutate(a.server, r, plan, in, load, func(_ pgx.Tx, _ authz.Principal, current commandTarget) (httpkit.Reply, access.Event, error) {
		return httpkit.OK(masked(result)), access.Event{Action: "code_plugin_runner." + string(in.Kind), Resource: "code_plugin_runner", ID: id, Project: &current.project}, nil
	})
}

func masked(result protocol.Result) protocol.Result {
	prompt := result.Prompt
	if prompt == nil || prompt.Type == "select" || prompt.Type == "confirm" {
		return result
	}
	safe := *prompt
	safe.Type = "password"
	output := result
	output.Prompt = &safe
	return output
}

func (a *API) runnerChange(ctx context.Context, id string) (access.WritePlan, error) {
	var project string
	if err := a.server.Pool.QueryRow(ctx, `SELECT project_id::text FROM olp.code_plugin_runners WHERE id=$1`, id).Scan(&project); err != nil {
		return access.WritePlan{}, err
	}
	return access.ProjectRow("code_plugin_runners", id).And(access.Change("code_project", project)), nil
}
