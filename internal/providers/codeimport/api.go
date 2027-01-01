package codeimport

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/antigravity"
	"github.com/tyk-swe/olp/internal/code/auth/claude"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/sessions/accounts"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/grants"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/plugin/abi"
)

type API struct {
	access    *access.Server
	providers *providers.Server
	plugins   *plugins.Host
}

func NewAPI(a *access.Server, providerServer *providers.Server, plugins *plugins.Host) *API {
	return &API{access: a, providers: providerServer, plugins: plugins}
}

func (s *API) Register(mux *http.ServeMux) {
	for _, adapter := range []code.Adapter{code.AdapterCodex, code.AdapterClaude, code.AdapterAntigravity} {
		s.access.Route(mux, "POST /api/v1/providers/{provider_id}/"+string(adapter)+"-import", s.importCredentials(adapter), access.MaxBody(128<<10), access.Deadline(providers.GrantStepTimeout))
	}
}

type credentialImportInput struct {
	Credentials string `json:"credentials"`
	SlotID      string `json:"slot_id"`
}

type credentialImportSlot struct {
	ID           string
	CredentialID *string
	Principal    string
}

func (s *API) importCredentials(adapter code.Adapter) access.Handler {
	return func(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
		return s.importCredentialsAs(r, p, adapter)
	}
}

func (s *API) importCredentialsAs(r *http.Request, p authz.Principal, adapter code.Adapter) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input credentialImportInput
	if err := httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	current, err := s.providers.ReadGrantImportTarget(r.Context(), id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(current.ProjectID, authz.Change); err != nil {
		return httpkit.Reply{}, err
	}
	if err := httpkit.Match(r, current.ETag); err != nil {
		return httpkit.Reply{}, err
	}
	cfg := current.Connection.Document()
	vendor, supported := codeadapter.ForConnection(cfg.Kind, cfg.AuthMode, cfg.ProfileID)
	if !supported || vendor.Adapter != adapter {
		return httpkit.Reply{}, problem.Invalid("credentials", "This connection does not use the selected subscription profile.")
	}
	served, err := cfg.Serving()
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := accounts.ValidateConnection(r.Context(), s.plugins, served, vendor); err != nil {
		return httpkit.Reply{}, problem.Invalid("credentials", "This connection must use the unmodified subscription plugin and configuration.")
	}
	slot, err := s.credentialImportSlot(r, id, input.SlotID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	client, err := s.providers.GrantImportClient(r.Context(), current)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer client.CloseIdleConnections()
	credentials, err := prepareCredentialImport(r.Context(), adapter, input.Credentials, cfg.Options.PluginOptions["client_id"], client)
	if err != nil {
		return httpkit.Reply{}, problem.Invalid("credentials", "Could not verify the supported credential format and original account. Sign in again and retry.")
	}
	refresh := credentials.refreshWithOptions(cfg.Options.PluginOptions)
	grant, err := s.plugins.RefreshGrant(r.Context(), cfg.ProfileRevision, refresh, client, credentials.secrets)
	if err != nil || grants.ValidateTokenMaterial(grant.AccessToken, grant.RefreshToken, grant.ExpiresIn) != nil || !credentials.matches(r.Context(), client, grant) || slot.CredentialID != nil && slot.Principal != grant.Principal {
		if auditErr := s.providers.AuditFailedGrantEnrollment(r, id); auditErr != nil {
			return httpkit.Reply{}, auditErr
		}
		return httpkit.Reply{}, problem.Invalid("credentials", "Could not verify the imported credentials for this account. Sign in again and retry.")
	}
	verified := abi.Grant{AccessToken: grant.AccessToken, RefreshToken: cmp.Or(grant.RefreshToken, credentials.refresh.RefreshToken),
		ExpiresIn: grant.ExpiresIn, Principal: grant.Principal, Facts: grant.Facts}
	return s.stageCredentialImport(r, current, slot, verified, adapter)
}

func (s *API) credentialImportSlot(r *http.Request, providerID, slotID string) (credentialImportSlot, error) {
	identifier, parseErr := uuid.Parse(slotID)
	if slotID != "" && parseErr != nil {
		return credentialImportSlot{}, problem.Invalid("slot_id", "Use a credential slot identifier.")
	}
	var slot credentialImportSlot
	err := s.access.Pool.QueryRow(r.Context(), `SELECT s.id::text,s.credential_id::text,coalesce(c.principal,'')
		FROM olp.provider_slots s LEFT JOIN olp.provider_credentials c ON c.id=s.credential_id
		WHERE s.provider_id=$1 AND (($3 AND s.is_default) OR (NOT $3 AND s.id=$2))`, providerID, identifier, slotID == "").Scan(&slot.ID, &slot.CredentialID, &slot.Principal)
	if errors.Is(err, pgx.ErrNoRows) {
		return credentialImportSlot{}, problem.Invalid("slot_id", "Unknown credential slot for this connection.")
	}
	return slot, err
}

func (s *API) stageCredentialImport(request *http.Request, current providers.GrantImportTarget, slot credentialImportSlot, grant abi.Grant, adapter code.Adapter) (httpkit.Reply, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), providers.GrantSettlementTimeout)
	defer cancel()
	r := request.WithContext(ctx)
	return access.Transact(s.access, r, access.ProjectRow("providers", current.ProviderID), func(tx pgx.Tx, principal authz.Principal) (string, error) {
		return s.providers.LockGrantImportETag(ctx, tx, principal, current.ProviderID)
	}, func(tx pgx.Tx, _ authz.Principal, etag string) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		completed, err := s.providers.StoreImportedGrant(ctx, tx, current, slot.ID, slot.CredentialID, grant,
			problem.Fail(409, string(adapter)+"_import_stale", "The credential slot changed during import. Reload before retrying."))
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: 201, ETag: completed.ETag, Body: completed}, access.Event{Action: "provider.grant.import", Resource: "provider_credential", ID: completed.CredentialID}, nil
	})
}

type importedCredential struct {
	refresh abi.GrantRefresh
	secrets []string
	matches func(context.Context, *http.Client, abi.Grant) bool
}

func (c importedCredential) refreshWithOptions(options map[string]string) abi.GrantRefresh {
	return abi.GrantRefresh{Profile: c.refresh.Profile, RefreshToken: c.refresh.RefreshToken, Facts: c.refresh.Facts, Options: options}
}

type verifiableCredentialImport interface {
	Verify(ctx context.Context, client *http.Client) (abi.GrantRefresh, error)
	VerifyWithAccessToken(ctx context.Context, client *http.Client, accessToken string) (abi.GrantRefresh, error)
	Secrets() []string
}

func verifyCredentialImport(ctx context.Context, client *http.Client, credentials verifiableCredentialImport, principal func(map[string]string) string) (importedCredential, error) {
	refresh, err := credentials.Verify(ctx, client)
	if err != nil {
		return importedCredential{}, err
	}
	return importedCredential{
		refresh: refresh,
		secrets: credentials.Secrets(),
		matches: func(ctx context.Context, client *http.Client, grant abi.Grant) bool {
			if grant.Principal == "" || grant.Principal != principal(refresh.Facts) || !maps.Equal(grant.Facts, refresh.Facts) {
				return false
			}
			verified, err := credentials.VerifyWithAccessToken(ctx, client, grant.AccessToken)
			if err != nil {
				return false
			}
			return principal(verified.Facts) != "" && principal(verified.Facts) == principal(refresh.Facts) && maps.Equal(verified.Facts, refresh.Facts)
		},
	}, nil
}

func prepareCredentialImport(ctx context.Context, adapter code.Adapter, input, clientID string, client *http.Client) (importedCredential, error) {
	switch adapter {
	case code.AdapterCodex:
		credentials, err := codex.ParseCredentialImport(input, time.Now())
		if err != nil {
			return importedCredential{}, err
		}
		return importedCredential{refresh: credentials.RefreshRequest(), secrets: credentials.Secrets(), matches: func(_ context.Context, _ *http.Client, grant abi.Grant) bool {
			return credentials.Matches(grant)
		}}, nil
	case code.AdapterClaude:
		credentials, err := claude.ParseCredentialImport(input, time.Now())
		if err != nil {
			return importedCredential{}, err
		}
		return verifyCredentialImport(ctx, client, credentials, claude.Principal)
	case code.AdapterAntigravity:
		credentials, err := antigravity.ParseCredentialImport(input, clientID, time.Now())
		if err != nil {
			return importedCredential{}, err
		}
		return verifyCredentialImport(ctx, client, credentials, func(facts map[string]string) string {
			return antigravity.Principal(facts["subject"], facts["project_id"])
		})
	default:
		return importedCredential{}, problem.Invalid("credentials", "This subscription profile does not support credential import.")
	}
}
