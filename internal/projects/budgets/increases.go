package budgets

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
)

const increaseJSON = `to_jsonb(i)||jsonb_build_object('amount',i.amount::text)`

type budgetIncreaseListItem struct {
	Amount         string          `json:"amount"`
	CreatedAt      string          `json:"created_at"`
	CreatedBy      string          `json:"created_by"`
	ETag           string          `json:"etag"`
	ExpiresAt      string          `json:"expires_at"`
	ID             string          `json:"id"`
	OrganizationID *string         `json:"organization_id"`
	OwnerID        string          `json:"owner_id"`
	ProjectID      *string         `json:"project_id"`
	Reason         string          `json:"reason"`
	RevokedAt      *string         `json:"revoked_at"`
	RevokedBy      *string         `json:"revoked_by"`
	StartsAt       string          `json:"starts_at"`
	Target         json.RawMessage `json:"target"`
	WindowEndsAt   string          `json:"window_ends_at"`
	WindowID       int64           `json:"window_id"`
	WindowKind     string          `json:"window_kind"`
}

func (a *API) increases(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := database.QueryRows[budgetIncreaseListItem](r.Context(), a.server.Pool, `SELECT i.amount::text,to_json(i.created_at)#>>'{}',i.created_by::text,
	i.etag::text,to_json(i.expires_at)#>>'{}',i.id::text,
	i.organization_id::text,i.owner_id::text,i.project_id::text,
	i.reason,to_json(i.revoked_at)#>>'{}',i.revoked_by::text,
	to_json(i.starts_at)#>>'{}',i.target,to_json(i.window_ends_at)#>>'{}',
	i.window_id,i.window_kind`+" FROM olp.budget_increases i WHERE i.id<$1 AND ($2 OR i.project_id=ANY($3::uuid[]) OR i.organization_id=ANY($5::uuid[])) ORDER BY i.id DESC LIMIT $4", page.Before, p.AllProjects, p.ProjectIDs(), page.Limit+1, p.OrganizationIDs())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item budgetIncreaseListItem) string { return item.ID }), nil
}

type increaseInput struct {
	Target    BudgetTarget `json:"target"`
	Window    string       `json:"window"`
	Amount    string       `json:"amount"`
	Reason    string       `json:"reason"`
	ExpiresAt *time.Time   `json:"expires_at"`
}

func (a *API) createIncrease(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var raw increaseInput
	if err := httpkit.Decode(r, &raw); err != nil {
		return httpkit.Reply{}, err
	}
	boundary, err := raw.Target.normalized()
	if err != nil {
		return httpkit.Reply{}, err
	}
	in := increaseInput{
		Target: boundary, Window: raw.Window, ExpiresAt: raw.ExpiresAt,
		Amount: strings.TrimSpace(raw.Amount), Reason: strings.TrimSpace(raw.Reason),
	}
	if err := validateIncreaseTerms(in.Window, in.Amount, in.Reason); err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, access.Create("budget_increases", nil, in.Target.Kind+":"+in.Target.ID+":"+in.Window).Authority(), in, func(tx pgx.Tx, p authz.Principal) (increaseTarget, error) {
		owner, project, policy, err := a.target(r, tx, p, in.Target)
		return increaseTarget{owner: owner, project: project, policy: policy}, err
	}, func(tx pgx.Tx, p authz.Principal, target increaseTarget) (httpkit.Reply, access.Event, error) {
		cap := capForWindow(target.policy, in.Window)
		if cap == nil {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("window", "This boundary has no permanent cap for the selected window.")
		}
		var now, end time.Time
		var window int64
		if err := tx.QueryRow(r.Context(), `SELECT now(),window_id,end_at FROM olp.budget_window($1,now())`, in.Window).Scan(&now, &window, &end); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		expires := increaseExpiry(in.ExpiresAt, end)
		if !expires.After(now) {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("expires_at", "Expiry must be in the future, within the current budget window.")
		}
		id, etag, err := insertIncrease(r.Context(), tx, p, increaseGrant{
			target: in.Target, owner: target.owner, project: target.project,
			windowKind: in.Window, windowID: window, windowEnd: end,
			amount: in.Amount, reason: in.Reason, expires: expires,
		})
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var data json.RawMessage
		readErr := tx.QueryRow(r.Context(), "SELECT "+increaseJSON+" FROM olp.budget_increases i WHERE id=$1", id).Scan(&data)
		reply := httpkit.Reply{Status: 201, Body: data, ETag: etag, Location: "/api/v1/budget-increases/" + id}
		return reply, access.Event{Action: "budget.increase.create", Resource: "budget_increase", ID: id, After: data}, readErr
	})
}

func increaseExpiry(requested *time.Time, end time.Time) time.Time {
	if requested != nil && requested.Before(end) {
		return requested.Truncate(time.Millisecond)
	}
	return end.Truncate(time.Millisecond)
}

type increaseGrant struct {
	target     BudgetTarget
	windowKind string
	amount     string
	reason     string
	owner      string
	project    *string
	windowID   int64
	windowEnd  time.Time
	expires    time.Time
}

func insertIncrease(ctx context.Context, tx pgx.Tx, p authz.Principal, grant increaseGrant) (string, string, error) {
	if err := checkActiveIncreaseLimit(ctx, tx, grant.owner, grant.windowKind); err != nil {
		return "", "", err
	}
	id, etag := ids.New(), ids.New()
	_, err := tx.Exec(ctx, `INSERT INTO olp.budget_increases(
		id,owner_id,project_id,organization_id,target,window_kind,window_id,amount,reason,starts_at,expires_at,window_ends_at,created_by,etag
	) VALUES($1,$2,$3,CASE WHEN $4::jsonb->>'kind'='organization' THEN ($4::jsonb->>'id')::uuid END,
		$4,$5,$6,$7,$8,now(),$9,$10,$11,$12)`,
		id, grant.owner, grant.project, grant.target, grant.windowKind, grant.windowID, grant.amount, grant.reason,
		grant.expires, grant.windowEnd, p.UserID(), etag)
	return id, etag, err
}

type increaseTarget struct {
	owner   string
	project *string
	policy  *authority.BudgetPolicy
}

func (a *API) revokeIncrease(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "increase_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.ProjectRow("budget_increases", id).Authority(), func(tx pgx.Tx, p authz.Principal) (BudgetTarget, error) {
		var target BudgetTarget
		var project *string
		var etag string
		if err := tx.QueryRow(r.Context(), "SELECT target,project_id::text,etag::text FROM olp.budget_increases WHERE id=$1 FOR UPDATE", id).Scan(&target, &project, &etag); err != nil {
			return BudgetTarget{}, err
		}
		if err := budgetIncreaseScope(p, target, project, authz.Change); err != nil {
			return BudgetTarget{}, err
		}
		operations := map[string]authz.Operation{"installation": authz.Settings, "organization": authz.ManageOrganization}
		operation, special := operations[target.Kind]
		if !special {
			operation = authz.Keys
		}
		if err := p.Authorize(operation); err != nil {
			return BudgetTarget{}, err
		}
		return target, httpkit.Match(r, etag)
	}, func(tx pgx.Tx, p authz.Principal, target BudgetTarget) (httpkit.Reply, access.Event, error) {
		if _, err := tx.Exec(r.Context(), `UPDATE olp.budget_increases SET revoked_at=COALESCE(revoked_at,now()),revoked_by=COALESCE(revoked_by,$2),etag=$3 WHERE id=$1`, id, p.UserID(), ids.New()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		_, err := release.AdvanceAuthority(r.Context(), tx)
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{
			Action:   "budget.increase.revoke",
			Resource: "budget_increase",
			ID:       id,
			Before:   map[string]any{"target": target, "revoked": false},
			After:    map[string]any{"target": target, "revoked": true},
		}, err
	})
}

func (a *API) increase(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "increase_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var data json.RawMessage
	var project *string
	var target BudgetTarget
	var etag string
	if err = a.server.Pool.QueryRow(r.Context(), "SELECT "+increaseJSON+",project_id::text,etag::text,target FROM olp.budget_increases i WHERE id=$1", id).Scan(&data, &project, &etag, &target); err != nil {
		return httpkit.Reply{}, err
	}
	if err = budgetIncreaseScope(p, target, project, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(data, etag), nil
}

func validateIncreaseTerms(window, amount, reason string) error {
	if !limits.ValidCostLimit(amount) {
		return problem.Invalid("amount", "Use a positive USD decimal with at most 12 integer and 12 fractional digits.")
	}
	if reason == "" || utf8.RuneCountInString(reason) > 256 || strings.ContainsAny(reason, "\x00\r\n") {
		return problem.Invalid("reason", "Give a single-line reason of 1–256 characters.")
	}
	if window != "day" && window != "week" && window != "month" {
		return problem.Invalid("window", "Choose day, week or month.")
	}
	return nil
}

func capForWindow(policy *authority.BudgetPolicy, window string) *string {
	if policy == nil {
		return nil
	}
	switch window {
	case "day":
		return policy.DailyCostLimit
	case "week":
		return policy.WeeklyCostLimit
	case "month":
		return policy.MonthlyCostLimit
	}
	return nil
}

func checkActiveIncreaseLimit(ctx context.Context, tx pgx.Tx, owner, window string) error {
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM olp.budget_increases WHERE owner_id=$1 AND window_kind=$2 AND revoked_at IS NULL AND expires_at>now()`, owner, window).Scan(&count); err != nil {
		return err
	}
	if count >= 8 {
		return problem.Fail(409, "budget_increase_limit", "At most eight active increases may apply to one budget window.")
	}
	return nil
}

func budgetIncreaseScope(p authz.Principal, target BudgetTarget, project *string, need authz.Need) error {
	if target.Kind == "organization" {
		return p.Organization(target.ID, need)
	}
	return p.Project(project, need)
}
