package admin

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/admin"
	"github.com/tyk-swe/olp/internal/code/sessions/accounts"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func (a *API) listAccounts(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return admin.List(a.access, r, p, accounts.AccountListQuery)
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
	return admin.Write(a.access, r, admin.Accounts, in.ProjectID, in, func(tx pgx.Tx, p authz.Principal, id, etag string, existing bool) (any, error) {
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
	return access.Transact(a.access, r, func(tx pgx.Tx, p authz.Principal) (string, error) {
		project, oldETag, err := accounts.ReadProjectETag(ctx, tx, id)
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
	return access.Mutate(a.access, r, id, func(tx pgx.Tx, p authz.Principal) (accounts.AccountProfile, error) {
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
