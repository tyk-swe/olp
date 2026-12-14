package admin

import (
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/sessions/accounts"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type codeAccountListItem struct {
	Runner                   json.RawMessage `json:"runner,omitempty"`
	Adapter                  *string         `json:"adapter"`
	Allowance                json.RawMessage `json:"allowance"`
	AllowanceReadAt          *string         `json:"allowance_read_at"`
	AllowanceReadRequestedAt *string         `json:"allowance_read_requested_at"`
	AllowanceSignal          string          `json:"allowance_signal"`
	AllowanceSignalReason    *string         `json:"allowance_signal_reason"`
	Cooldowns                json.RawMessage `json:"cooldowns"`
	CredentialID             *string         `json:"credential_id"`
	CycleAnchor              *string         `json:"cycle_anchor"`
	Draining                 bool            `json:"draining"`
	Eligible                 bool            `json:"eligible"`
	Enabled                  bool            `json:"enabled"`
	ETag                     string          `json:"etag"`
	ExtraUsageEnabled        *bool           `json:"extra_usage_enabled"`
	GrantState               string          `json:"grant_state"`
	Health                   string          `json:"health"`
	HealthObservedAt         *string         `json:"health_observed_at"`
	ID                       string          `json:"id"`
	LastActivityAt           *string         `json:"last_activity_at"`
	MaxConcurrency           *int32          `json:"max_concurrency"`
	Models                   json.RawMessage `json:"models"`
	Name                     string          `json:"name"`
	Principal                string          `json:"principal"`
	ProjectID                string          `json:"project_id"`
	ProviderID               string          `json:"provider_id"`
	RemainingPins            int64           `json:"remaining_pins"`
	ResearchEligible         bool            `json:"research_eligible"`
	ResearchServices         json.RawMessage `json:"research_services"`
	UnavailableUntil         *string         `json:"unavailable_until"`
}

func viewer(p authz.Principal) string {
	if p.Kind != "user" {
		return ""
	}
	return p.UserID()
}

func (a *API) listAccounts(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	pool := r.URL.Query().Get("pool_id")
	if pool != "" {
		if !ids.Valid(pool) {
			return httpkit.Reply{}, problem.Invalid("pool_id", "Choose a valid pool.")
		}
		project := r.URL.Query().Get("project_id")
		if project != "" && !ids.Valid(project) {
			return httpkit.Reply{}, problem.Invalid("project_id", "Choose a valid project.")
		}
		if p.Authorize(authz.Configure) != nil || (project != "" && p.Project(&project, authz.Change) != nil) {
			return httpkit.Reply{}, problem.NotFound
		}
	}
	return list(a.server, r, p, func(item codeAccountListItem) string { return item.ID }, accounts.AccountListQuery, false, nil, listParam{"@viewer", viewer(p)}, listParam{"@pool", pool})
}

func (a *API) writeAccount(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input accounts.Input
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	in, err := input.Validated()
	if err != nil {
		return httpkit.Reply{}, err
	}
	return Write(a.server, r, Accounts, in.ProjectID, in.Name, in, func(tx pgx.Tx, p authz.Principal, id, etag string, existing bool) (any, error) {
		return accounts.Save(r.Context(), tx, p, id, etag, in, existing)
	})
}

func (a *API) setDrain(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input struct {
		Draining *bool `json:"draining"`
	}
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if input.Draining == nil {
		return httpkit.Reply{}, problem.Invalid("draining", "Set draining to true or false.")
	}
	ctx := r.Context()
	return access.Transact(a.server, r, access.ProjectRow("code_accounts", id), func(tx pgx.Tx, p authz.Principal) (string, error) {
		project, oldETag, err := accounts.ReadProjectETag(ctx, tx, id, viewer(p))
		if err != nil {
			return "", err
		}
		if err := p.Project(&project, authz.Change); err != nil {
			return "", err
		}
		return project, httpkit.Match(r, oldETag)
	}, func(tx pgx.Tx, _ authz.Principal, project string) (httpkit.Reply, access.Event, error) {
		etag := ids.New()
		body, err := accounts.SetDraining(ctx, tx, id, *input.Draining, etag)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(body, etag), access.Event{Action: drainAction(*input.Draining), Resource: "code_account", ID: id, Project: &project}, nil
	})
}

func drainAction(draining bool) string {
	if draining {
		return "code_account.drain"
	}
	return "code_account.resume"
}

func (a *API) requestAllowanceRead(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, access.ProjectRow("code_accounts", id), id, func(tx pgx.Tx, p authz.Principal) (accounts.AccountProfile, error) {
		profile, err := accounts.ReadProfile(r.Context(), tx, id)
		if err != nil {
			return accounts.AccountProfile{}, err
		}
		project := profile.ProjectID
		return profile, p.Project(&project, authz.Change)
	}, func(tx pgx.Tx, _ authz.Principal, profile accounts.AccountProfile) (httpkit.Reply, access.Event, error) {
		signal, known := adapter.AllowanceSignalForProfile(profile.Kind, profile.AuthMode, profile.ProfileID)
		if !known || !signal.ActiveQualified {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("adapter", "Only accounts with a proven allowance signal support an active allowance read.")
		}
		body, err := accounts.RequestAllowanceRead(r.Context(), tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		project := profile.ProjectID
		return httpkit.OK(body), access.Event{Action: "code_account.allowance_read", Resource: "code_account", ID: id, Project: &project}, nil
	})
}
