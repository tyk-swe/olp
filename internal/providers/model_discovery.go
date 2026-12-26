package providers

import (
	"cmp"
	"context"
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
func (s *Server) prepareProbe(r *http.Request, id string) (*record, probe.Target, error) {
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
			local, ref, err = s.drafts.readLocalOrRef(r.Context(), tx, *slot.CredentialID)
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
		credential, err := s.resolveReference(r.Context(), *snapshot.reference)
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
	ProviderID       string    `json:"provider_id,omitempty"`
	Succeeded        bool      `json:"succeeded"`
	CheckedAt        time.Time `json:"checked_at"`
	ProbeType        string    `json:"probe_type"`
	Detail           string    `json:"detail"`
	DiscoveredModels *int      `json:"discovered_models"`
}

func (s *Server) runProbe(ctx context.Context, target probe.Target) probeReply {
	defer clear(target.Credential)
	reply := probeReply{ProviderID: target.ProviderID, CheckedAt: time.Now().UTC(), ProbeType: "models"}
	models, err := s.prober.ListModelFacts(ctx, target)
	if err != nil {
		reply.Detail = probe.Classify(err).Detail
		return reply
	}
	reply.Succeeded = true
	reply.DiscoveredModels = new(len(models))
	reply.Detail = fmt.Sprintf("Reached the upstream; %d models listed.", len(models))
	return reply
}

type probeDraftRequest struct {
	Configuration       connection.Configuration `json:"configuration"`
	Credential          *string                  `json:"credential"`
	CredentialReference *store.Reference         `json:"credential_reference,omitempty"`
	Model               *string                  `json:"model"`
	ProjectID           *string                  `json:"project_id"`
}

func checkDraftProbeConfiguration(cfg connection.Configuration, credential secrets.Credential) error {
	if cfg.Grant() {
		return problem.Fail(422, "grant_enrollment_required", "Sign in upstream after saving this provider before testing the connection.")
	}
	if cfg.Options.Network != nil && cfg.Options.Network.CredentialID != "" {
		return problem.Invalid("configuration.options.network.credential_id", "Save the provider before probing with a stored network credential.")
	}
	switch {
	case cfg.CredentialRequired() && credential == nil:
		return problem.Invalid("credential", "This authentication mode requires a credential.")
	case !cfg.CredentialRequired() && credential != nil:
		return problem.Invalid("credential", "This authentication mode takes no stored credential.")
	}
	return nil
}

func (s *Server) validateDraftProbe(ctx context.Context, q database.Queryer, p authz.Principal, input probeDraftRequest, credential secrets.Credential) (connection.Prepared, error) {
	if err := authorizeCredential(p, credential); err != nil {
		return connection.Prepared{}, err
	}
	prepared, err := s.drafts.Prepare(ctx, q, input.Configuration)
	if err != nil {
		return connection.Prepared{}, err
	}
	if err := checkDraftProbeConfiguration(prepared.Document(), credential); err != nil {
		return connection.Prepared{}, err
	}
	return prepared, nil
}

func (s *Server) runDraftProbe(ctx context.Context, prepared connection.Prepared, credential secrets.Credential, model *string) (probeReply, error) {
	raw, err := s.resolveCredential(ctx, credential)
	if err != nil {
		return probeReply{}, err
	}
	target := probe.Target{Connection: prepared, Credential: raw}
	if model != nil && *model != "" {
		target.ProbeModels = []string{*model}
	}
	return s.runProbe(ctx, target), nil
}

func (s *Server) probeDraft(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input probeDraftRequest
	if err := httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	credential, err := decodeCredential(input.Credential, input.CredentialReference)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if input.Model != nil {
		if err := connection.ValidModelName("model", *input.Model); err != nil {
			return httpkit.Reply{}, err
		}
	}
	plan := access.WritePlan{}.InProject(input.ProjectID)
	if digest := input.Configuration.PluginDigest(); digest != "" {
		plan = plan.With(database.Root("plugins", digest, database.Shared))
	}
	prepared, err := access.Prepare(s.access, r, plan, func(tx pgx.Tx, p authz.Principal) (connection.Prepared, error) {
		if err := s.access.RequireProject(r.Context(), tx, p, input.ProjectID); err != nil {
			return connection.Prepared{}, err
		}
		return s.validateDraftProbe(r.Context(), tx, p, input, credential)
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	reply, err := s.runDraftProbe(r.Context(), prepared, credential, input.Model)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(reply), nil
}

func (s *Server) probe(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	current, target, err := s.prepareProbe(r, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	reply := s.runProbe(r.Context(), target)
	if err = s.recordProbe(r, "provider.probe", current, reply.CheckedAt, reply.Succeeded, reply.Detail); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(reply, current.ETag), nil
}

func (s *Server) recordProbe(r *http.Request, action string, observed *record, at time.Time, succeeded bool, detail string) error {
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

func (s *Server) discover(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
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
	current, target, err := s.prepareProbe(r, id)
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
		if err := s.drafts.storeDiscoveredModels(r.Context(), tx, locked, models, upstream, at); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply, err := s.drafts.detailReply(r.Context(), tx, id)
		return reply, access.Event{Action: "provider.discover", Resource: "provider", ID: id}, err
	})
}
