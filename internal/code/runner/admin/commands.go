package admin

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type commandTarget struct {
	project, placement  string
	established, online bool
}

func commandOwner(ctx context.Context, id string) access.Load[commandTarget] {
	return func(tx pgx.Tx, p authz.Principal) (commandTarget, error) {
		var target commandTarget
		err := tx.QueryRow(ctx, `SELECT r.project_id::text,r.placement,r.identity_id IS NOT NULL,
			r.session_id IS NOT NULL AND coalesce(r.online_until>now(),false)
			FROM olp.code_plugin_runners r JOIN olp.code_plugin_builds b ON b.id=r.build_id
			WHERE r.id=$1 AND r.owner_id=$2 AND r.revoked_at IS NULL AND b.revoked_at IS NULL FOR SHARE OF b`, id, p.UserID()).Scan(&target.project, &target.placement, &target.established, &target.online)
		if err != nil {
			return commandTarget{}, err
		}
		return target, p.Project(&target.project, authz.View)
	}
}

func (t commandTarget) allow(in protocol.Command) error {
	if in.Kind != "answer" && in.Answer != "" {
		return problem.Invalid("answer", "Only send an answer for an active prompt.")
	}
	switch in.Kind {
	case "start", "answer":
		if t.placement == protocol.Paired {
			return problem.Invalid("kind", "Sign in locally on the paired runner.")
		}
		if t.established {
			return problem.Invalid("kind", "Pair a new runner to change accounts.")
		}
	case "inspect", "cancel", "refresh", "usage", "checkin", "action", "renew":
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
		return httpkit.OK(masked(result)), access.Event{Action: "code_plugin_runner." + in.Kind, Resource: "code_plugin_runner", ID: id, Project: &current.project}, nil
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
