package imports

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/usage/billing/reconcile"
	"github.com/tyk-swe/olp/internal/usage/billing/source"
)

var (
	errProviderMissing = problem.Fail(http.StatusNotFound, "not_found", "The provider does not exist.")
	errImportMissing   = problem.Fail(http.StatusNotFound, "not_found", "The provider has no billing import.")
	errImportDisabled  = problem.Fail(http.StatusConflict, "billing_import_disabled", "Enable the billing import before scheduling a run.")
)

type API struct {
	server *access.Server
	vault  Vault
}

func NewAPI(server *access.Server, store secrets.SecretStore) *API {
	return &API{server: server, vault: Vault{Keys: store.Keys, Installation: store.Installation}}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/providers/{provider_id}/billing-import", a.get)
	a.server.Route(mux, "PUT /api/v1/providers/{provider_id}/billing-import", a.put)
	a.server.Route(mux, "DELETE /api/v1/providers/{provider_id}/billing-import", a.remove)
	a.server.Route(mux, "POST /api/v1/providers/{provider_id}/billing-import/run", a.run)
	a.server.Route(mux, "GET /api/v1/providers/{provider_id}/invoiced-costs", a.invoicedCosts)
}

func (a *API) get(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := a.visible(r.Context(), p, id); err != nil {
		return httpkit.Reply{}, err
	}
	current, found, err := readRecord(r.Context(), a.server.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if !found {
		return httpkit.Reply{}, errImportMissing
	}
	body, err := document(current)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(body, current.ETag), nil
}

type putInput struct {
	Enabled    *bool           `json:"enabled"`
	Scope      json.RawMessage `json:"scope"`
	Credential json.RawMessage `json:"credential"`
}

func (a *API) put(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input putInput
	if err := httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if bytes.Equal(bytes.TrimSpace(input.Credential), []byte("null")) {
		return httpkit.Reply{}, problem.Invalid("credential", "credential cannot be null; delete the billing import instead")
	}
	return access.Mutate(a.server, r, access.ProjectRow("providers", id), input, a.changeable(r.Context(), id), func(tx pgx.Tx, p authz.Principal, owner provider) (httpkit.Reply, access.Event, error) {
		existing, found, err := lockRecord(r.Context(), tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := httpkit.Match(r, matchETag(owner, existing, found)); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		desired, err := parseDesired(owner, existing, input)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		etag, err := Save(r.Context(), tx, a.vault, id, desired, p.UserID())
		if err != nil {
			return httpkit.Reply{}, access.Event{}, credentialInvalid(err)
		}
		if found {
			return a.reply(r, tx, id, "provider.billing_import.update", http.StatusOK, etag)
		}
		return a.reply(r, tx, id, "provider.billing_import.create", http.StatusCreated, etag)
	})
}

func matchETag(owner provider, existing record, found bool) string {
	if found {
		return existing.ETag
	}
	return owner.ETag
}

func parseDesired(owner provider, existing record, input putInput) (Desired, error) {
	src, err := source.For(owner.Configuration.Kind)
	if err != nil {
		return Desired{}, err
	}
	scope, err := src.Scope(cmpBytes(input.Scope, existing.Scope, json.RawMessage(`{}`)))
	if err != nil {
		return Desired{}, err
	}
	desired := Desired{Enabled: input.Enabled == nil || *input.Enabled, Scope: scope}
	if len(input.Credential) == 0 {
		return desired, nil
	}
	credential, err := src.Credential(input.Credential)
	if err != nil {
		return Desired{}, err
	}
	return Desired{Enabled: desired.Enabled, Scope: scope, Credential: &credential}, nil
}

func cmpBytes(values ...json.RawMessage) json.RawMessage {
	for _, value := range values {
		if len(value) > 0 {
			return value
		}
	}
	return nil
}

func credentialInvalid(err error) error {
	switch {
	case errors.Is(err, ErrCredentialRequired):
		return problem.Invalid("credential", "credential is required to create a billing import")
	case errors.Is(err, ErrCredentialIncompatible):
		return problem.Invalid("credential", "supply a credential compatible with the billing source")
	}
	return err
}

func (a *API) remove(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.ProjectRow("providers", id), a.changeable(r.Context(), id), func(tx pgx.Tx, _ authz.Principal, _ provider) (httpkit.Reply, access.Event, error) {
		existing, found, err := lockRecord(r.Context(), tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if !found {
			return httpkit.Reply{}, access.Event{}, errImportMissing
		}
		if err := httpkit.Match(r, existing.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := Remove(r.Context(), tx, id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{Action: "provider.billing_import.delete", Resource: "provider", ID: id}, nil
	})
}

func (a *API) run(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, access.ProjectRow("providers", id), nil, a.changeable(r.Context(), id), func(tx pgx.Tx, p authz.Principal, _ provider) (httpkit.Reply, access.Event, error) {
		etag := ids.New()
		if err := scheduleNow(r.Context(), tx, id, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return a.reply(r, tx, id, "provider.billing_import.run", http.StatusAccepted, etag)
	})
}

func (a *API) reply(r *http.Request, tx pgx.Tx, id, action string, status int, etag string) (httpkit.Reply, access.Event, error) {
	current, _, err := readRecord(r.Context(), tx, id)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	body, err := document(current)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	return httpkit.Reply{Status: status, ETag: etag, Body: body}, access.Event{Action: action, Resource: "provider", ID: id}, nil
}

func (a *API) visible(ctx context.Context, p authz.Principal, id string) error {
	owner, found, err := readProvider(ctx, a.server.Pool, id)
	if err != nil {
		return err
	}
	if !found {
		return errProviderMissing
	}
	return p.Project(owner.ProjectID, authz.View)
}

func (a *API) changeable(ctx context.Context, id string) func(pgx.Tx, authz.Principal) (provider, error) {
	return func(tx pgx.Tx, p authz.Principal) (provider, error) {
		owner, found, err := lockProvider(ctx, tx, id)
		if err != nil {
			return provider{}, err
		}
		if !found {
			return provider{}, errProviderMissing
		}
		return owner, p.Project(owner.ProjectID, authz.Change)
	}
}

type importStatus = struct {
	ImportedFrom    nullable.Nullable[openapi_types.Date] `json:"imported_from"`
	ImportedThrough nullable.Nullable[openapi_types.Date] `json:"imported_through"`
	LastErrorCode   nullable.Nullable[string]             `json:"last_error_code"`
	LastImportAt    nullable.Nullable[time.Time]          `json:"last_import_at"`
	LastSuccessAt   nullable.Nullable[time.Time]          `json:"last_success_at"`
	NextImportAt    nullable.Nullable[time.Time]          `json:"next_import_at"`
	SourceRevision  nullable.Nullable[string]             `json:"source_revision"`
}

func document(r record) (contract.BillingImport, error) {
	var scope contract.BillingScope
	if err := scope.UnmarshalJSON(r.Scope); err != nil {
		return contract.BillingImport{}, err
	}
	return contract.BillingImport{
		CredentialConfigured: r.CredentialID != nil,
		Enabled:              r.Enabled,
		Etag:                 r.ETag,
		ProviderId:           r.ProviderID,
		Scope:                scope,
		Source:               r.Source,
		Status: importStatus{
			ImportedFrom:    valueOrNull(dateOf(r.ImportedFrom)),
			ImportedThrough: valueOrNull(dateOf(r.ImportedThrough)),
			LastErrorCode:   valueOrNull(r.LastErrorCode),
			LastImportAt:    valueOrNull(r.LastImportAt),
			LastSuccessAt:   valueOrNull(r.LastSuccessAt),
			NextImportAt:    valueOrNull(r.NextImportAt),
			SourceRevision:  valueOrNull(r.SourceRevision),
		},
	}, nil
}

func dateOf(value *time.Time) *openapi_types.Date {
	if value == nil {
		return nil
	}
	return &openapi_types.Date{Time: *value}
}

func valueOrNull[T any](value *T) nullable.Nullable[T] {
	if value == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*value)
}

type invoicedCost = struct {
	Amount    string             `json:"amount"`
	Currency  string             `json:"currency"`
	Day       openapi_types.Date `json:"day"`
	FetchedAt time.Time          `json:"fetched_at"`
	LineItem  string             `json:"line_item"`
	Source    string             `json:"source"`
}

func (a *API) invoicedCosts(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := a.visible(r.Context(), p, id); err != nil {
		return httpkit.Reply{}, err
	}
	window, err := reconcile.ParseRange(r.URL.Query())
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := invoiced(r.Context(), a.server.Pool, id, window)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusOK, Body: contract.InvoicedCostListResponse{Items: items}}, nil
}
