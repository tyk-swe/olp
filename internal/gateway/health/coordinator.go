package health

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

type Grants interface {
	GrantGeneration(credentialID string) int64
	CredentialRefused(credentialID string, generation int64)
}

type Coordinator struct {
	*Tracker
	grants    Grants
	shared    *fleet.State
	fleet     *Fleet
	unhealthy func(string) bool
	log       *slog.Logger
}

func New(now func() time.Time, grants Grants, shared *fleet.State, log *slog.Logger) *Coordinator {
	mirror := NewFleet(now)
	return &Coordinator{Tracker: NewTracker(now), grants: grants, shared: shared, fleet: mirror, unhealthy: mirror.Unhealthy, log: log}
}

func (h *Coordinator) Run(ctx context.Context) {
	if h.shared != nil {
		h.fleet.Follow(ctx, h.Tracker, h.shared, time.Second, h.log)
	}
}

func (h *Coordinator) Unhealthy() func(string) bool {
	if h == nil || !h.fleet.Marked() {
		return nil
	}
	return h.unhealthy
}

func (h *Coordinator) generation(slot *routing.Slot) int64 {
	if slot.CredentialID == nil {
		return 0
	}
	return h.grants.GrantGeneration(*slot.CredentialID)
}

func credentialKey(slot *routing.Slot, generation int64) string {
	if slot.CredentialID == nil {
		return "credential:ambient"
	}
	if generation == 0 {
		return "credential:" + *slot.CredentialID
	}
	return "credential:" + *slot.CredentialID + ":" + strconv.FormatInt(generation, 10)
}

func (h *Coordinator) local(provider string, slot *routing.Slot, generation int64) bool {
	return h.CoolingDown(provider, slot.ID) || h.CoolingDown(provider, credentialKey(slot, generation))
}

func (h *Coordinator) SkipLocal(provider string, slot *routing.Slot) bool {
	return h.shared == nil && h.local(provider, slot, h.generation(slot))
}

const coordinationTimeout = 250 * time.Millisecond

func (h *Coordinator) Cooling(ctx context.Context, provider string, slot *routing.Slot) bool {
	generation := h.generation(slot)
	if h.local(provider, slot, generation) {
		return true
	}
	if h.shared == nil {
		return false
	}
	credential, target := fleet.CredentialScope(provider, slot.CredentialID, generation), fleet.SlotScope(slot.ID)
	if h.fleet.MirroringCooldowns() {
		return h.fleet.Cooling(credential, target)
	}
	check, cancel := context.WithTimeout(ctx, coordinationTimeout)
	defer cancel()
	cooling, err := h.shared.Cooling(check, credential, target)
	if err != nil {
		h.log.Warn("shared cooldown not read", "provider_id", provider, "slot_id", slot.ID, "error", err)
		return false
	}
	return cooling
}

type Failure struct {
	Class             string
	Status            int
	RetryAfter        time.Duration
	CredentialRefused bool
	CallerCredential  bool
	Dispatched        bool
}

func (h *Coordinator) SkipSiblings(ctx context.Context, provider string, slot *routing.Slot, generation int64, failure Failure) bool {
	credential := failure.Class == string(upstream.Credential)
	limited := failure.Class == string(upstream.RateLimit)
	if failure.CallerCredential && (credential || limited || failure.CredentialRefused) {
		return true
	}
	if failure.Dispatched && slot.CredentialID != nil && (failure.CredentialRefused || credential || failure.Status == http.StatusUnauthorized) {
		h.grants.CredentialRefused(*slot.CredentialID, generation)
	}
	policy := h.effectivePolicy(provider)
	switch {
	case credential:
		if generation != h.generation(slot) {
			return false
		}
		duration := policy.CredentialCooldown
		h.CooldownFor(provider, credentialKey(slot, generation), duration)
		h.publish(ctx, provider, fleet.CredentialScope(provider, slot.CredentialID, generation), duration)
	case limited:
		duration := policy.CooldownDuration(failure.RetryAfter)
		h.CooldownFor(provider, slot.ID, duration)
		h.publish(ctx, provider, fleet.SlotScope(slot.ID), duration)
	default:
		return true
	}
	return false
}

func (h *Coordinator) GrantRefreshed(provider, credential string) {
	generation := max(0, h.grants.GrantGeneration(credential)-1)
	h.EndCooldown(provider, credentialKey(&routing.Slot{CredentialID: &credential}, generation))
	h.publish(context.Background(), provider, fleet.CredentialScope(provider, &credential, generation), 0)
}

func (h *Coordinator) publish(ctx context.Context, provider, scope string, duration time.Duration) {
	if h.shared == nil {
		return
	}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), coordinationTimeout)
	defer cancel()
	if err := h.shared.Cooldown(record, scope, duration); err != nil {
		h.log.Warn("shared cooldown not recorded", "provider_id", provider, "error", err)
	}
	if duration == 0 {
		h.fleet.PublishCooldown(scope, time.Time{})
		return
	}
	h.fleet.PublishCooldown(scope, h.now().Add(duration))
}
