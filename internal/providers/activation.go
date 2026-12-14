package providers

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func (row slotRow) observedPrincipal() string {
	if row.CredentialRevoked || row.CredentialLapsed {
		return ""
	}
	return row.CredentialPrincipal
}

func (row slotRow) published(authMode connectors.AuthMode) routing.RevisionSlot {
	slot := routing.Slot{
		ID: row.ID, Name: row.Name, Enabled: row.Enabled, Priority: row.Priority, Weight: row.Weight,
		AllowedModels: row.Restrictions.AllowedModels, AllowedRoutes: row.Restrictions.AllowedRoutes, AllowedAPIKeys: row.Restrictions.AllowedAPIKeys,
		Limits: row.Limits,
	}
	var principal string
	if connectors.SecretRequired(authMode) {
		slot.Enabled = slot.Enabled && !row.CredentialRevoked
		slot.CredentialID = row.CredentialID
		slot.CredentialVersion = row.CredentialVersion
		principal = row.observedPrincipal()
	}
	return routing.RevisionSlot{Slot: slot, Default: row.Default, ObservedPrincipal: principal}
}

type activationReply struct {
	ID                string            `json:"id"`
	State             providerState     `json:"state"`
	ETag              string            `json:"etag"`
	RuntimeGeneration release.Published `json:"runtime_generation"`
}

func checkActivationSlot(cfg connection.Configuration, slots []slotRow) (*slotRow, error) {
	slot := selectProbeSlot(slots, cfg, nil)
	if slot == nil {
		return nil, problem.Fail(422, "credential_required", "Enable a credential slot before activating this connection.")
	}
	if err := checkSlotCredential(cfg, *slot); err != nil {
		return nil, err
	}
	return slot, nil
}

func (s *draftService) activateProvider(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return providerMutation(s.access, r, publishPlan, "provider.activate", nil, func(ctx context.Context, tx pgx.Tx, p authz.Principal, locked *record) (httpkit.Reply, error) {
		activated, err := s.activateDraft(ctx, tx, p, locked)
		if err != nil {
			return httpkit.Reply{}, err
		}
		reply := httpkit.Detail(activationReply{
			ID:                locked.ID,
			State:             stateActive,
			ETag:              activated.ETag,
			RuntimeGeneration: activated.Generation,
		}, activated.ETag)
		return reply, nil
	})
}

func (s *draftService) disableProvider(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return providerMutation(s.access, r, publishPlan, "provider.disable", nil, func(ctx context.Context, tx pgx.Tx, p authz.Principal, current *record) (httpkit.Reply, error) {
		disabled, err := s.disable(ctx, tx, p, current)
		if err != nil {
			return httpkit.Reply{}, err
		}
		return httpkit.Detail(credentialChange{ProviderID: current.ID, ETag: disabled.ETag, RuntimeGeneration: &disabled.Generation}, disabled.ETag), nil
	})
}

type activatedProvider struct {
	ETag       string
	Generation release.Published
}

func (s *draftService) verifyActivationCredential(ctx context.Context, tx pgx.Tx, cfg connection.Configuration, slots []slotRow) error {
	slot, err := checkActivationSlot(cfg, slots)
	if err != nil {
		return err
	}
	if !cfg.CredentialRequired() {
		return nil
	}
	local, _, err := s.credentials.readLocalOrRef(ctx, tx, *slot.CredentialID)
	defer clear(local)
	return err
}

func buildRevisionModels(models []storedModel) ([]routing.RevisionModel, error) {
	if len(models) == 0 {
		return nil, problem.Fail(422, "no_enabled_models", "Enable at least one model before activating.")
	}
	published := make([]routing.RevisionModel, 0, len(models))
	for _, m := range models {
		if len(m.Capabilities) == 0 {
			return nil, problem.Fail(422, "certification_required", "Model "+m.UpstreamModel+" declares no capabilities.")
		}
		rm := routing.RevisionModel{ID: m.ID, UpstreamModel: m.UpstreamModel, DisplayName: m.DisplayName, Listing: m.Listing}
		for _, c := range m.Capabilities {
			rm.Capabilities = append(rm.Capabilities, routing.RevisionCapability{Operation: c.Operation, Surface: c.Surface, Mode: c.Mode, Source: c.Source, CertifiedAt: c.CertifiedAt, ToolCalls: c.ToolCalls})
		}
		published = append(published, rm)
	}
	return published, nil
}

func buildRevisionSlots(configuration connection.Configuration, slots []slotRow) ([]routing.RevisionSlot, *int, error) {
	var credentialVersion *int
	revisionSlots := make([]routing.RevisionSlot, 0, len(slots))
	for i := range slots {
		slot := slots[i].published(configuration.AuthMode)
		if err := slots[i].credentialFits(configuration); err != nil {
			return nil, nil, err
		}
		if slot.Enabled && configuration.CredentialRequired() && slot.CredentialID == nil {
			return nil, nil, problem.Fail(422, "credential_required", "Slot "+slot.Name+" has no credential.")
		}
		if slot.Default {
			credentialVersion = slot.CredentialVersion
		}
		revisionSlots = append(revisionSlots, slot)
	}
	return revisionSlots, credentialVersion, nil
}

func (s *draftService) activateDraft(ctx context.Context, tx pgx.Tx, p authz.Principal, current *record) (activatedProvider, error) {
	prepared, err := connection.Prepare(ctx, s.connectionPolicy(tx), current.Connection.Document())
	if err != nil {
		return activatedProvider{}, err
	}
	configuration := prepared.Document()
	if err := validateNetworkReference(ctx, tx, current.ID, configuration.Options.Network); err != nil {
		return activatedProvider{}, err
	}
	slots, err := loadSlots(ctx, tx, current.ID)
	if err != nil {
		return activatedProvider{}, err
	}
	if err := s.verifyActivationCredential(ctx, tx, configuration, slots); err != nil {
		return activatedProvider{}, err
	}
	models, err := enabledModels(ctx, tx, current.ID)
	if err != nil {
		return activatedProvider{}, err
	}
	published, err := buildRevisionModels(models)
	if err != nil {
		return activatedProvider{}, err
	}
	revisionSlots, credentialVersion, err := buildRevisionSlots(configuration, slots)
	if err != nil {
		return activatedProvider{}, err
	}
	modelsJSON, err := json.Marshal(published)
	if err != nil {
		return activatedProvider{}, err
	}
	slotsJSON, err := json.Marshal(revisionSlots)
	if err != nil {
		return activatedProvider{}, err
	}
	configurationJSON, err := json.Marshal(prepared)
	if err != nil {
		return activatedProvider{}, err
	}
	revisionID, etag := ids.New(), ids.New()
	var revision int
	if err = tx.QueryRow(ctx, "INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,credential_version,source_etag,activated_by) VALUES($1,$2,(SELECT coalesce(max(revision),0)+1 FROM olp.provider_revisions WHERE provider_id=$2),$3,$4,$5,$6,$7,$8,$9) RETURNING revision", revisionID, current.ID, current.Name, configurationJSON, modelsJSON, slotsJSON, credentialVersion, current.ETag, p.UserID()).Scan(&revision); err != nil {
		return activatedProvider{}, err
	}
	if _, err = tx.Exec(ctx, "UPDATE olp.providers SET state='active',active_revision=$2,active_revision_id=$3,draft_dirty=false,etag=$4,updated_at=now() WHERE id=$1", current.ID, revision, revisionID, etag); err != nil {
		return activatedProvider{}, err
	}
	if err = s.activated(ctx, tx, current.ID, p.UserID()); err != nil {
		return activatedProvider{}, err
	}
	generation, err := release.Publish(ctx, tx, p.UserID())
	if err != nil {
		return activatedProvider{}, err
	}
	return activatedProvider{ETag: etag, Generation: generation}, nil
}

func (s *draftService) disable(ctx context.Context, tx pgx.Tx, p authz.Principal, current *record) (activatedProvider, error) {
	if current.State != stateActive {
		return activatedProvider{}, problem.Fail(409, "invalid_state", "Only active connections can be disabled.")
	}
	etag := ids.New()
	if _, err := tx.Exec(ctx, "UPDATE olp.providers SET state='disabled',etag=$2,updated_at=now() WHERE id=$1", current.ID, etag); err != nil {
		return activatedProvider{}, err
	}
	generation, err := release.Publish(ctx, tx, p.UserID())
	if err != nil {
		return activatedProvider{}, err
	}
	return activatedProvider{ETag: etag, Generation: generation}, nil
}
