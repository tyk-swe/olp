package providers

import (
	"cmp"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/probe"
)

type preparedProbe struct {
	provider   *record
	models     []string
	credential []byte
	reference  *store.Reference
}

// Project scope is checked first so a provider outside it answers 404 before
// its precondition or credential is consulted.
func (s *modelService) prepare(r *http.Request, id string) (*record, probe.Target, error) {
	snapshot, err := access.Prepare(s.access, r, providerPlan(id), func(tx pgx.Tx, p authz.Principal) (preparedProbe, error) {
		current, err := readProbeProvider(r, p, tx, id)
		if err != nil {
			return preparedProbe{}, err
		}
		slots, err := loadSlots(r.Context(), tx, current.ID)
		if err != nil {
			return preparedProbe{}, err
		}
		cfg := current.Connection.Document()
		slot := selectProbeSlot(slots, cfg)
		if slot == nil {
			return preparedProbe{}, problem.Fail(422, "credential_required", "Enable a credential slot before probing this connection.")
		}
		if err := checkSlotCredential(cfg, *slot); err != nil {
			return preparedProbe{}, err
		}
		rows, err := tx.Query(r.Context(), "SELECT upstream_model FROM olp.provider_models WHERE provider_id=$1 ORDER BY enabled DESC,upstream_model LIMIT 2000", id)
		if err != nil {
			return preparedProbe{}, err
		}
		models, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return preparedProbe{}, err
		}
		var local []byte
		var ref *store.Reference
		if cfg.CredentialRequired() {
			local, ref, err = s.credentials.readLocalOrRef(r.Context(), tx, *slot.CredentialID)
			if err != nil {
				return preparedProbe{}, err
			}
		}
		return preparedProbe{provider: current, models: models, credential: local, reference: ref}, nil
	})
	if err != nil {
		return nil, probe.Target{}, err
	}
	if snapshot.reference != nil {
		credential, err := s.credentials.resolveReference(r.Context(), *snapshot.reference)
		if err != nil {
			return nil, probe.Target{}, err
		}
		return snapshot.provider, snapshot.provider.target(credential, snapshot.models...), nil
	}
	return snapshot.provider, snapshot.provider.target(snapshot.credential, snapshot.models...), nil
}

func readProbeProvider(r *http.Request, p authz.Principal, q database.Queryer, id string) (*record, error) {
	current, err := readProvider(r.Context(), q, id)
	if err != nil {
		return nil, err
	}
	if err := p.Project(current.ProjectID, authz.Change); err != nil {
		return nil, err
	}
	return current, httpkit.Match(r, current.ETag)
}

type probeReply struct {
	ProviderID       string    `json:"provider_id"`
	Succeeded        bool      `json:"succeeded"`
	CheckedAt        time.Time `json:"checked_at"`
	ProbeType        string    `json:"probe_type"`
	Detail           string    `json:"detail"`
	DiscoveredModels *int      `json:"discovered_models"`
}

type probeConfigurationRequest struct {
	Configuration       connection.Configuration `json:"configuration"`
	Credential          *string                  `json:"credential"`
	CredentialReference *store.Reference         `json:"credential_reference,omitempty"`
	Model               *string                  `json:"model"`
	ProjectID           *string                  `json:"project_id"`
}

type statelessProbeReply struct {
	Succeeded        bool      `json:"succeeded"`
	CheckedAt        time.Time `json:"checked_at"`
	ProbeType        string    `json:"probe_type"`
	Detail           string    `json:"detail"`
	DiscoveredModels *int      `json:"discovered_models"`
}

func probeOutcome(models []probe.DiscoveredModel, err error) (bool, *int, string) {
	if err != nil {
		return false, nil, probe.Classify(err).Detail
	}
	return true, new(len(models)), fmt.Sprintf("Reached the upstream; %d models listed.", len(models))
}

func (s *modelService) probeConfiguration(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var q database.Queryer
	if s.access != nil && s.access.Pool != nil {
		return s.probeConfigurationReadOnly(r, p)
	}
	return s.probeConfigurationWithQueryer(r, p, q)
}

func (s *modelService) probeConfigurationReadOnly(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var input probeConfigurationRequest
	if err := httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	credential, err := decodeCredential(input.Credential, input.CredentialReference)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := authorizeCredential(p, credential); err != nil {
		return httpkit.Reply{}, err
	}
	if input.Model != nil {
		if err := connection.ValidModelName("model", *input.Model); err != nil {
			return httpkit.Reply{}, err
		}
	}
	prepared, err := readTx(r.Context(), s.access.Pool, func(tx pgx.Tx) (connection.Prepared, error) {
		if err := s.access.RequireProject(r.Context(), tx, p, input.ProjectID); err != nil {
			return connection.Prepared{}, err
		}
		return s.drafts.Prepare(r.Context(), tx, input.Configuration)
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return s.executeStatelessProbe(r, prepared, credential, input.Model)
}

func (s *modelService) probeConfigurationWithQueryer(r *http.Request, p authz.Principal, q database.Queryer) (httpkit.Reply, error) {
	var input probeConfigurationRequest
	if err := httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	credential, err := decodeCredential(input.Credential, input.CredentialReference)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := authorizeCredential(p, credential); err != nil {
		return httpkit.Reply{}, err
	}
	if input.Model != nil {
		if err := connection.ValidModelName("model", *input.Model); err != nil {
			return httpkit.Reply{}, err
		}
	}
	if err := s.access.RequireProject(r.Context(), q, p, input.ProjectID); err != nil {
		return httpkit.Reply{}, err
	}
	prepared, err := s.drafts.Prepare(r.Context(), q, input.Configuration)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return s.executeStatelessProbe(r, prepared, credential, input.Model)
}

func (s *modelService) executeStatelessProbe(r *http.Request, prepared connection.Prepared, credential secrets.Credential, model *string) (httpkit.Reply, error) {
	cfg := prepared.Document()
	if cfg.Grant() {
		return httpkit.Reply{}, problem.Invalid("configuration.auth_mode", "Save the provider and complete upstream sign-in before testing a grant-authenticated connection.")
	}
	if cfg.Options.Network != nil && cfg.Options.Network.CredentialID != "" {
		return httpkit.Reply{}, problem.Invalid("configuration.options.network.credential_id", "Save the provider before selecting a network credential.")
	}
	switch {
	case cfg.CredentialRequired() && credential == nil:
		return httpkit.Reply{}, problem.Invalid("credential", "This authentication mode requires a credential.")
	case !cfg.CredentialRequired() && credential != nil:
		return httpkit.Reply{}, problem.Invalid("credential", "This authentication mode takes no stored credential.")
	}
	var secret []byte
	switch src := credential.(type) {
	case secrets.Sealed:
		secret = []byte(src.Secret)
	case secrets.External:
		resolved, err := s.credentials.resolveReference(r.Context(), src.Reference)
		if err != nil {
			return httpkit.Reply{}, err
		}
		secret = resolved
	}
	var probeModels []string
	if model != nil {
		probeModels = []string{*model}
	}
	target := probe.Target{
		Connection:  prepared,
		Credential:  secret,
		ProbeModels: probeModels,
	}
	defer clear(target.Credential)
	at := time.Now().UTC()
	models, err := s.prober.ListModelFacts(r.Context(), target)
	succeeded, discovered, detail := probeOutcome(models, err)
	return httpkit.OK(statelessProbeReply{
		Succeeded:        succeeded,
		CheckedAt:        at,
		ProbeType:        "models",
		Detail:           detail,
		DiscoveredModels: discovered,
	}), nil
}

func (s *modelService) probe(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	current, target, err := s.prepare(r, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer clear(target.Credential)
	at := time.Now().UTC()
	models, err := s.prober.ListModelFacts(r.Context(), target)
	succeeded, discovered, detail := probeOutcome(models, err)
	if err = s.recordProbe(r, "provider.probe", current, at, succeeded, detail); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(probeReply{
		ProviderID:       id,
		Succeeded:        succeeded,
		CheckedAt:        at,
		ProbeType:        "models",
		Detail:           detail,
		DiscoveredModels: discovered,
	}, current.ETag), nil
}

func (s *modelService) recordProbe(r *http.Request, action string, observed *record, at time.Time, succeeded bool, detail string) error {
	_, err := access.Transact(s.access, r, access.ProjectRow("providers", observed.ID), unchangedSince(r.Context(), observed, "the probe"), func(tx pgx.Tx, p authz.Principal, current *record) (httpkit.Reply, access.Event, error) {
		if err := storeProbe(r.Context(), tx, current.ID, at, succeeded, detail); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{}, access.Event{Action: action, Resource: "provider", ID: current.ID, Failed: !succeeded}, nil
	})
	return err
}

func probeStatus(succeeded bool) string {
	if succeeded {
		return "succeeded"
	}
	return "failed"
}

type discoverRequest struct {
	Models []struct {
		UpstreamModel string `json:"upstream_model"`
		DisplayName   string `json:"display_name"`
	} `json:"models"`
}

func (s *modelService) discover(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input discoverRequest
	if err = httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if len(input.Models) > 2000 {
		return httpkit.Reply{}, problem.Invalid("models", "Declare at most 2000 models per request.")
	}
	var models []probe.DiscoveredModel
	seen := map[string]bool{}
	for _, m := range input.Models {
		if err = connection.ValidModelName("models.upstream_model", m.UpstreamModel); err != nil {
			return httpkit.Reply{}, err
		}
		displayName := cmp.Or(m.DisplayName, m.UpstreamModel)
		if err = connection.ValidModelName("models.display_name", displayName); err != nil {
			return httpkit.Reply{}, err
		}
		if !seen[m.UpstreamModel] {
			seen[m.UpstreamModel] = true
			models = append(models, probe.DiscoveredModel{Name: m.UpstreamModel, Display: displayName})
		}
	}
	current, target, err := s.prepare(r, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer clear(target.Credential)
	upstream := len(models) == 0
	at := time.Now().UTC()
	if upstream {
		listed, err := s.prober.ListModelFacts(r.Context(), target)
		if err != nil {
			pe := probe.Classify(err)
			if err := s.recordProbe(r, "provider.discover", current, at, false, pe.Detail); err != nil {
				return httpkit.Reply{}, err
			}
			return httpkit.Reply{}, problem.Fail(422, "discovery_failed", pe.Detail)
		}
		models = listed
	}
	return access.Transact(s.access, r, access.ProjectRow("providers", id), unchangedSince(r.Context(), current, "discovery"), func(tx pgx.Tx, p authz.Principal, locked *record) (httpkit.Reply, access.Event, error) {
		if err := s.storeDiscoveredModels(r.Context(), tx, locked, models, upstream, at); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply, err := s.drafts.detailReply(r.Context(), tx, id)
		return reply, access.Event{Action: "provider.discover", Resource: "provider", ID: id}, err
	})
}
