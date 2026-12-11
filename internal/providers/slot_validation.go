package providers

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/providers/connection"
)

type slotValidationInput struct {
	provider *record
	slot     *slotRow
	models   []storedModel
}

type slotValidationSnapshot struct {
	slotValidationInput
	credential []byte
	reference  *store.Reference
}

func (s *slotService) prepareSlotValidation(r *http.Request, id, slotID string) (slotValidationInput, []byte, error) {
	ctx := r.Context()
	snapshot, err := access.Prepare(s.access, r, providerPlan(id), func(tx pgx.Tx, p authz.Principal) (slotValidationSnapshot, error) {
		current, err := readProvider(ctx, tx, id)
		if err != nil {
			return slotValidationSnapshot{}, err
		}
		if err := p.Project(current.ProjectID, authz.Change); err != nil {
			return slotValidationSnapshot{}, err
		}
		slots, err := loadSlots(ctx, tx, id)
		if err != nil {
			return slotValidationSnapshot{}, err
		}
		slot := findSlot(slots, slotID)
		if slot == nil {
			return slotValidationSnapshot{}, pgx.ErrNoRows
		}
		models, err := enabledModels(ctx, tx, id)
		if err != nil {
			return slotValidationSnapshot{}, err
		}
		var local []byte
		var ref *store.Reference
		if cfg := current.Connection.Document(); cfg.CredentialRequired() {
			if slot.CredentialID == nil {
				return slotValidationSnapshot{}, problem.Fail(422, "credential_required", "This slot has no credential to validate.")
			}
			if slot.CredentialRevoked {
				return slotValidationSnapshot{}, problem.Fail(422, "credential_revoked", "This slot references a revoked credential.")
			}
			if slot.CredentialLapsed {
				return slotValidationSnapshot{}, problem.Fail(422, "credential_lapsed", "This slot's grant lapsed. Re-enroll its grant.")
			}
			if err = slot.credentialFits(cfg); err != nil {
				return slotValidationSnapshot{}, err
			}
			local, ref, err = s.credentials.readLocalOrRef(ctx, tx, *slot.CredentialID)
			if err != nil {
				return slotValidationSnapshot{}, err
			}
		}
		return slotValidationSnapshot{
			slotValidationInput: slotValidationInput{provider: current, slot: slot, models: models},
			credential:          local,
			reference:           ref,
		}, nil
	})
	if err != nil {
		return slotValidationInput{}, nil, err
	}
	if snapshot.reference != nil {
		credential, err := s.credentials.resolveReference(ctx, *snapshot.reference)
		if err != nil {
			return slotValidationInput{}, nil, err
		}
		return snapshot.slotValidationInput, credential, nil
	}
	return snapshot.slotValidationInput, snapshot.credential, nil
}

func (s *slotService) storeSlotValidation(ctx context.Context, tx pgx.Tx, current *record, slot *slotRow, models []storedModel, succeeded bool) error {
	slotID := slot.ID
	var validatedAt *time.Time
	var fingerprint *string
	if succeeded {
		validatedAt = new(time.Now().UTC())
		computed, err := slot.validationFingerprint(current.Connection.Document(), models)
		if err != nil {
			return err
		}
		fingerprint = &computed
	}
	if _, err := tx.Exec(ctx, "UPDATE olp.provider_slots SET validated_at=$2,validated_fingerprint=$3 WHERE id=$1", slotID, validatedAt, fingerprint); err != nil {
		return err
	}
	return nil
}

func (row slotRow) certificationTime(cfg connection.Configuration, models []storedModel) *time.Time {
	var at *time.Time
	for _, model := range models {
		if !row.allowsModel(model) {
			continue
		}
		if len(model.Capabilities) == 0 {
			return nil
		}
		for _, capability := range model.Capabilities {
			if capability.Source != "certified" || capability.CertifiedAt == nil || capability.CredentialFingerprint != row.credentialFingerprint(cfg) {
				return nil
			}
			if at == nil || capability.CertifiedAt.Before(*at) {
				at = capability.CertifiedAt
			}
		}
	}
	return at
}

// A successful live proof clears the shared rejection for the exact version
// and logical slot. Serving processes consult this authority without a stale
// local shadow when distributed coordination is available.
func clearValidatedCooldowns(ctx context.Context, quota QuotaSource, log *slog.Logger, providerID string, slot slotRow) {
	if quota == nil {
		return
	}
	cooldownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	scopes := []string{fleet.SlotScope(slot.ID), fleet.CredentialScope(providerID, slot.CredentialID, slot.GrantGeneration)}
	for _, scope := range scopes {
		if err := quota.Cooldown(cooldownCtx, scope, 0); err != nil {
			log.Warn("validated credential cooldown could not be cleared", "provider_id", providerID)
		}
	}
}
