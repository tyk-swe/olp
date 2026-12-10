package routing

import (
	"cmp"
	"slices"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
)

// Eligibility is whether a credential version may serve and, when it may not,
// why. Planning, slot availability and dispatch all ask for it, so plan and
// attempt records name the same reason.
type Eligibility string

const (
	// Eligible is the only eligibility that serves.
	Eligible Eligibility = ""
	// Revoked marks a credential version an operator revoked.
	Revoked Eligibility = "revoked"
	// Lapsed marks a credential version whose grant lapsed: it can no longer
	// be refreshed, or whose original profile was not recorded. Only a new
	// grant enrollment replaces it.
	Lapsed Eligibility = "lapsed"
	// StaleAuthority withholds every credential version: the last authority
	// read is too old to vouch for any of them.
	StaleAuthority Eligibility = "stale_authority"
	// ExternalUnavailable makes a failed or expired store resolution visible in
	// route plans; a static credential is never substituted for a reference.
	ExternalUnavailable Eligibility = "external_secret_unavailable"
)

// SelectSlots is shared by previews and execution. Live revocations, cooldowns
// and capacity are checked by the executor immediately before dispatch.
func SelectSlots(provider Provider, model string, route Route, keyID, operation, surface, mode string, affinity []byte) []Slot {
	routeID, err := route.routingUUID.resolve(route.RoutingID)
	if err != nil {
		return nil
	}
	secretRequired := connectors.SecretRequired(provider.Connector().AuthMode)
	if len(provider.Slots) == 1 {
		slot := provider.Slots[0]
		if !slot.Allows(model, route.Slug, keyID) || secretRequired && slot.CredentialID == nil {
			return nil
		}
		if _, err := slot.idUUID.resolve(slot.ID); err != nil {
			return nil
		}
		return []Slot{slot}
	}
	type ranked struct {
		slot  Slot
		id    uuid.UUID
		score float64
	}
	rows := make([]ranked, 0, len(provider.Slots))
	for _, slot := range provider.Slots {
		if !slot.Allows(model, route.Slug, keyID) || secretRequired && slot.CredentialID == nil {
			continue
		}
		id, err := slot.idUUID.resolve(slot.ID)
		if err != nil {
			continue
		}
		rows = append(rows, ranked{slot: slot, id: id})
	}
	if len(rows) <= 1 {
		if len(rows) == 0 {
			return nil
		}
		return []Slot{rows[0].slot}
	}
	for i := range rows {
		rows[i].score = Score(routeID, rows[i].id, rows[i].slot.Weight, operation, surface, mode, affinity)
	}
	slices.SortStableFunc(rows, func(a, b ranked) int {
		if order := cmp.Compare(a.slot.Priority, b.slot.Priority); order != 0 {
			return order
		}
		return cmp.Compare(b.score, a.score)
	})
	out := make([]Slot, len(rows))
	for i, row := range rows {
		out[i] = row.slot
	}
	return out
}
