package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/probe"
)

func (s *Server) models(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	d, err := s.drafts.visibleDetail(r.Context(), s.access.Pool, p, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	models, err := queryModels(r.Context(), s.access.Pool, "SELECT "+modelColumns+" FROM olp.provider_models WHERE provider_id=$1 AND id<$2 ORDER BY id DESC LIMIT $3", id, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items := make([]modelReply, len(models))
	for i, m := range models {
		items[i] = m.reply()
	}
	return httpkit.Detail(struct {
		httpkit.ListBody[modelReply]
		Provider *detail `json:"provider"`
	}{httpkit.ListPage(items, page, modelID), d}, d.ETag), nil
}

const maxBatchModelUpdates = 64

type setModelRequest struct {
	Enabled      bool                     `json:"enabled"`
	Capabilities *[]connection.Capability `json:"capabilities"`
}

type setModelsRequest struct {
	ModelIDs []string `json:"model_ids"`
	Enabled  *bool    `json:"enabled"`
}

func parseBatchModelIDs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, problem.Invalid("model_ids", "Choose at least one model.")
	}
	if len(raw) > maxBatchModelUpdates {
		return nil, problem.Invalid("model_ids", fmt.Sprintf("Choose up to %d models.", maxBatchModelUpdates))
	}
	seen := make(map[string]struct{}, len(raw))
	unique := make([]string, 0, len(raw))
	for _, value := range raw {
		parsed, err := uuid.Parse(value)
		if err != nil || parsed == uuid.Nil {
			return nil, problem.Invalid("model_ids", "Use valid model UUIDs.")
		}
		id := parsed.String()
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	slices.Sort(unique)
	return unique, nil
}

func (s *Server) setModel(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	modelID, err := httpkit.IDParam(r, "model_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input setModelRequest
	if err = httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	event := access.Event{Action: "provider.model.update", Resource: "provider_model", ID: modelID}
	return s.updateModels(r, id, []string{modelID}, input, event)
}

func (s *Server) setModels(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input setModelsRequest
	if err = httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if input.Enabled == nil {
		return httpkit.Reply{}, problem.Invalid("enabled", "Specify whether the models should be enabled.")
	}
	modelIDs, err := parseBatchModelIDs(input.ModelIDs)
	if err != nil {
		return httpkit.Reply{}, err
	}
	event := access.Event{Action: "provider.models.update", Resource: "provider", ID: id}
	return s.updateModels(r, id, modelIDs, setModelRequest{Enabled: *input.Enabled}, event)
}

func (s *Server) updateModels(r *http.Request, id string, modelIDs []string, input setModelRequest, event access.Event) (httpkit.Reply, error) {
	ctx := r.Context()
	return access.Transact(s.access, r, providerPlan(id), changeable(ctx, id), func(tx pgx.Tx, _ authz.Principal, current *record) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := setDraftModels(ctx, tx, current, modelIDs, input); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply, err := s.drafts.detailReply(ctx, tx, id)
		return reply, event, err
	})
}

func (input setModelRequest) capabilitiesFor(transport connectors.Config, current []storedCapability) ([]storedCapability, error) {
	if input.Capabilities == nil {
		if input.Enabled && len(current) == 0 {
			return declaredCapabilities(probe.InitialCapabilities(transport)), nil
		}
		return current, nil
	}
	requested, err := connection.ValidCapabilities(*input.Capabilities)
	if err != nil {
		return nil, err
	}
	existing := make(map[connection.Capability]storedCapability, len(current))
	for _, c := range current {
		if c.Source != "declared" {
			existing[c.Capability] = c
		}
	}
	capabilities := declaredCapabilities(requested)
	for i, c := range requested {
		if !probe.ConfigurationCertifiable(transport, c) {
			return nil, problem.Fail(422, "capability_unavailable", "This connector does not support the requested tuple.")
		}
		if kept, ok := existing[c]; ok {
			capabilities[i] = kept
		}
	}
	return capabilities, nil
}

func setDraftModels(ctx context.Context, tx pgx.Tx, current *record, modelIDs []string, input setModelRequest) error {
	if len(modelIDs) > 0 {
		models, err := queryModels(ctx, tx, "SELECT "+modelColumns+" FROM olp.provider_models WHERE provider_id=$1 AND id = ANY($2::uuid[]) ORDER BY id FOR UPDATE", current.ID, modelIDs)
		if err != nil {
			return err
		}
		if len(models) != len(modelIDs) {
			return pgx.ErrNoRows
		}
		transport := current.Connection.Transport()
		updatedIDs := make([]string, len(models))
		encodedCaps := make([][]byte, len(models))
		for i, m := range models {
			capabilities, err := input.capabilitiesFor(transport, m.Capabilities)
			if err != nil {
				return err
			}
			encoded, err := json.Marshal(capabilities)
			if err != nil {
				return err
			}
			updatedIDs[i] = m.ID
			encodedCaps[i] = encoded
		}
		if _, err := tx.Exec(ctx, `UPDATE olp.provider_models AS m
			SET enabled=$2,capabilities=u.capabilities
			FROM unnest($3::uuid[],$4::jsonb[]) AS u(id,capabilities)
			WHERE m.provider_id=$1 AND m.id=u.id`, current.ID, input.Enabled, updatedIDs, encodedCaps); err != nil {
			return err
		}
	}
	_, err := touch(ctx, tx, current.ID)
	return err
}

func (s *Drafts) storeDiscoveredModels(ctx context.Context, tx pgx.Tx, current *record, models []probe.DiscoveredModel, upstream bool, at time.Time) error {
	document := current.Connection.Document()
	metadata := maps.Clone(document.Options.Models)
	if len(models) > 0 {
		modelIDs := make([]string, len(models))
		upstreamModels := make([]string, len(models))
		displayNames := make([]string, len(models))
		for i, m := range models {
			facts, merged, err := connection.MergeDiscoveredFacts(metadata, m.Name, m.Metadata)
			if err != nil {
				return err
			}
			if merged {
				if metadata == nil {
					metadata = map[string]json.RawMessage{}
				}
				metadata[m.Name] = facts
			}
			modelIDs[i] = ids.New()
			upstreamModels[i] = m.Name
			displayNames[i] = m.Display
		}
		if _, err := tx.Exec(ctx, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities,discovered_at)
			SELECT u.id,$1,u.upstream_model,u.display_name,false,'[]'::jsonb,$5
			FROM unnest($2::uuid[],$3::text[],$4::text[]) AS u(id,upstream_model,display_name)
			ON CONFLICT(provider_id,upstream_model) DO UPDATE SET display_name=excluded.display_name,discovered_at=excluded.discovered_at`,
			current.ID, modelIDs, upstreamModels, displayNames, at); err != nil {
			return err
		}
	}
	document.Options.Models = metadata
	changed, err := s.updateDraft(ctx, tx, current, updateRequest{Name: current.Name, Configuration: document})
	if err != nil {
		return err
	}
	if upstream {
		if err = storeProbe(ctx, tx, current.ID, at, true, fmt.Sprintf("Discovered %d models.", len(models))); err != nil {
			return err
		}
	}
	if !changed {
		_, err = touch(ctx, tx, current.ID)
		return err
	}
	return nil
}

func storeProbe(ctx context.Context, tx pgx.Tx, id string, at time.Time, succeeded bool, detail string) error {
	_, err := tx.Exec(ctx, "UPDATE olp.providers SET last_probe_at=$2,last_probe_status=$3,last_probe_detail=$4 WHERE id=$1 AND (last_probe_at IS NULL OR last_probe_at <= $2)", id, at, probeStatus(succeeded), detail)
	return err
}
