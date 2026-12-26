package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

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

func (s *modelService) models(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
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
	for _, id := range raw {
		if !ids.Valid(id) {
			return nil, problem.Invalid("model_ids", "Use valid model UUIDs.")
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	slices.Sort(unique)
	return unique, nil
}

func lockModel(ctx context.Context, tx pgx.Tx, providerID, modelID string) (storedModel, error) {
	return scanModel(tx.QueryRow(ctx, "SELECT "+modelColumns+" FROM olp.provider_models WHERE provider_id=$1 AND id=$2 FOR UPDATE", providerID, modelID))
}

func (s *modelService) setModel(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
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
	return access.Transact(s.access, r, access.ProjectRow("providers", id), changeable(r.Context(), id), func(tx pgx.Tx, p authz.Principal, current *record) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := s.setDraftModel(r.Context(), tx, current, modelID, input); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply, err := s.drafts.detailReply(r.Context(), tx, id)
		return reply, access.Event{Action: "provider.model.update", Resource: "provider_model", ID: modelID}, err
	})
}

func (s *modelService) setModels(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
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
	return access.Transact(s.access, r, access.ProjectRow("providers", id), changeable(r.Context(), id), func(tx pgx.Tx, p authz.Principal, current *record) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := s.setDraftModels(r.Context(), tx, current, modelIDs, *input.Enabled); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply, err := s.drafts.detailReply(r.Context(), tx, id)
		return reply, access.Event{Action: "provider.models.update", Resource: "provider", ID: id}, err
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

func (s *modelService) updateDraftModel(ctx context.Context, tx pgx.Tx, current *record, modelID string, input setModelRequest) error {
	m, err := lockModel(ctx, tx, current.ID, modelID)
	if err != nil {
		return err
	}
	capabilities, err := input.capabilitiesFor(current.Connection.Transport(), m.Capabilities)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(capabilities)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE olp.provider_models SET enabled=$3,capabilities=$4 WHERE provider_id=$1 AND id=$2", current.ID, modelID, input.Enabled, encoded)
	return err
}

func (s *modelService) setDraftModel(ctx context.Context, tx pgx.Tx, current *record, modelID string, input setModelRequest) error {
	if err := s.updateDraftModel(ctx, tx, current, modelID, input); err != nil {
		return err
	}
	_, err := touch(ctx, tx, current.ID)
	return err
}

func (s *modelService) setDraftModels(ctx context.Context, tx pgx.Tx, current *record, modelIDs []string, enabled bool) error {
	input := setModelRequest{Enabled: enabled}
	for _, modelID := range modelIDs {
		if err := s.updateDraftModel(ctx, tx, current, modelID, input); err != nil {
			return err
		}
	}
	_, err := touch(ctx, tx, current.ID)
	return err
}

func (s *modelService) storeDiscoveredModels(ctx context.Context, tx pgx.Tx, current *record, models []probe.DiscoveredModel, upstream bool, at time.Time) error {
	document := current.Connection.Document()
	metadata := maps.Clone(document.Options.Models)
	for _, m := range models {
		facts, merged, err := connection.MergeDiscoveredFacts(metadata, m.Name, m.Metadata)
		if err != nil {
			return err
		}
		if merged {
			metadata[m.Name] = facts
		}
		if _, err = tx.Exec(ctx, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities,discovered_at) VALUES($1,$2,$3,$4,false,'[]',$5)
			ON CONFLICT(provider_id,upstream_model) DO UPDATE SET display_name=excluded.display_name,discovered_at=excluded.discovered_at`, ids.New(), current.ID, m.Name, m.Display, at); err != nil {
			return err
		}
	}
	document.Options.Models = metadata
	changed, err := s.drafts.updateDraft(ctx, tx, current, updateRequest{Name: current.Name, Configuration: document})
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
