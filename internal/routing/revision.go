package routing

import (
	"cmp"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
)

// RevisionModel is the published shape of one enabled model inside a provider
// revision. Provider activation writes it; publication reads it.
type RevisionModel struct {
	ID            string               `json:"id"`
	UpstreamModel string               `json:"upstream_model"`
	DisplayName   string               `json:"display_name"`
	Capabilities  []RevisionCapability `json:"capabilities"`
}

// RevisionCapability records whether a tuple was certified when activated.
type RevisionCapability struct {
	Operation   string     `json:"operation"`
	Surface     string     `json:"surface"`
	Mode        string     `json:"mode"`
	Source      string     `json:"source"`
	ToolCalls   bool       `json:"tool_calls,omitempty"`
	CertifiedAt *time.Time `json:"certified_at,omitempty"`
}

// RevisionSlot is the published shape of one credential slot.
type RevisionSlot struct {
	Slot
	Default bool `json:"default"`
	// ObservedPrincipal is the upstream principal grant enrollment observed
	// for the slot's unrevoked credential version, if a grant backs it.
	ObservedPrincipal string `json:"observed_principal,omitempty"`
}

type ConfigurationOptions struct {
	config.Options[string]
	Limits            *Limits               `json:"limits"`
	Commitment        *Commitment           `json:"commitment,omitempty"`
	HealthProbe       *HealthProbe          `json:"health_probe,omitempty"`
	HealthPolicy      *HealthPolicyOverride `json:"health_policy,omitempty"`
	SharedTokenQuotas []SharedTokenQuota    `json:"shared_token_quotas,omitempty"`
}

// Configuration is the subset of a provider configuration the gateway needs.
type Configuration struct {
	config.Identity[string]
	Options ConfigurationOptions `json:"options"`
}

// PublishedTarget is the stored shape of one route revision target. The
// provider model identity doubles as the routing identity so affinity survives
// revisions that keep the same target.
type PublishedTarget struct {
	ID              string   `json:"id"`
	ProviderModelID string   `json:"provider_model_id"`
	ProviderID      string   `json:"provider_id"`
	ProviderName    string   `json:"provider_name"`
	ProviderModel   string   `json:"provider_model"`
	Priority        int      `json:"priority"`
	Weight          int64    `json:"weight"`
	TimeoutMS       int64    `json:"timeout_ms"`
	Position        int      `json:"position"`
	Tags            []string `json:"tags,omitempty"`
	Shadow          *Shadow  `json:"shadow,omitempty"`
}

// ProviderRevision contains scanned metadata and the stored documents of one
// provider revision. The caller selects the revision and its current state,
// and the installed plugin a plugin provider's revision pins, which the database publisher selects.
type ProviderRevision struct {
	ID, RevisionID, Name, State  string
	ProjectID                    *string
	Configuration, Models, Slots []byte
	InstalledPlugin              []byte
}

// DecodeProviderRevision reconstructs a serving provider without consulting
// current authority or normalizing stored limits. Publication owns empty-limit
// normalization; retained resources preserve the admitted revision's limits.
func DecodeProviderRevision(revision ProviderRevision) (Provider, error) {
	var cfg Configuration
	var models []RevisionModel
	var slots []RevisionSlot
	err := json.Unmarshal(revision.Configuration, &cfg)
	if err == nil {
		err = json.Unmarshal(revision.Models, &models)
	}
	if err == nil {
		err = json.Unmarshal(revision.Slots, &slots)
	}
	var plugin *connectors.PluginProfile
	if err == nil && cfg.Kind == connectors.KindPlugin {
		plugin, err = connectors.DecodePluginProfile(cfg.ProfileRevision, revision.InstalledPlugin, cfg.ProfileID)
	}
	if err != nil {
		return Provider{}, fmt.Errorf("provider %s revision: %w", revision.ID, err)
	}
	provider := Provider{
		Identity:          cfg.Identity,
		Options:           cfg.Options.Options,
		Plugin:            plugin,
		ID:                revision.ID,
		RevisionID:        revision.RevisionID,
		Name:              revision.Name,
		Enabled:           revision.State == "active",
		ProjectID:         revision.ProjectID,
		Limits:            cfg.Options.Limits,
		HealthProbe:       cfg.Options.HealthProbe,
		HealthPolicy:      cfg.Options.HealthPolicy,
		Commitment:        cfg.Options.Commitment,
		SharedTokenQuotas: cfg.Options.SharedTokenQuotas,
		Capabilities:      []Capability{},
	}
	for _, model := range models {
		for _, capability := range model.Capabilities {
			if capability.Source == "declared" || capability.Source == "certified" {
				provider.Capabilities = append(provider.Capabilities, Capability{Model: model.UpstreamModel, Operation: capability.Operation, Surface: capability.Surface, Mode: capability.Mode, ToolCalls: capability.ToolCalls})
			}
		}
	}
	for _, slot := range slots {
		provider.Slots = append(provider.Slots, slot.Slot)
		if slot.Default {
			provider.ActiveCredential = slot.CredentialID
			provider.DefaultSlotID = slot.ID
		}
	}
	provider.ObservedPrincipal = ObservedPrincipal(slots)
	return provider, nil
}

func ObservedPrincipal(slots []RevisionSlot) string {
	var principal string
	for _, slot := range slots {
		if slot.ObservedPrincipal == "" {
			continue
		}
		if principal != "" && principal != slot.ObservedPrincipal {
			return ""
		}
		principal = slot.ObservedPrincipal
	}
	return principal
}

// RouteRevision contains scanned metadata and the stored documents of one
// route revision. Target array order is retained; the position field does not
// reorder it.
type RouteRevision struct {
	ID, Slug, RevisionID                  string
	Revision                              int
	OverallTimeout                        int64
	MaxAttempts                           int
	PublishedAt                           time.Time
	ProjectID                             *string
	Operations, Targets, Policy, Fidelity []byte
	Behavior                              []byte
	ExposeUpstreamModels                  bool
}

// DecodeRouteRevision reconstructs a route without checking ownership,
// operation eligibility, or current publication authority.
func DecodeRouteRevision(revision RouteRevision) (Route, error) {
	route := Route{
		ID: revision.ID, Slug: revision.Slug, RevisionID: revision.RevisionID,
		Revision: revision.Revision, OverallTimeout: revision.OverallTimeout,
		MaxAttempts: revision.MaxAttempts, PublishedAt: revision.PublishedAt.UTC(),
		ProjectID: revision.ProjectID, RoutingID: revision.ID,
		ExposeUpstreamModels: revision.ExposeUpstreamModels,
	}
	var targets []PublishedTarget
	err := json.Unmarshal(revision.Operations, &route.Operations)
	if err == nil {
		err = json.Unmarshal(revision.Targets, &targets)
	}
	if err != nil {
		return Route{}, fmt.Errorf("route %s revision: %w", revision.Slug, err)
	}
	if len(revision.Policy) > 0 {
		if err = json.Unmarshal(revision.Policy, &route.Policy); err != nil {
			return Route{}, fmt.Errorf("route %s policy: %w", revision.Slug, err)
		}
	}
	route.Fidelity, err = DecodeFidelity(revision.Fidelity)
	if err != nil {
		return Route{}, fmt.Errorf("route %s fidelity: %w", revision.Slug, err)
	}
	if route.Behavior, err = DecodeBehavior(revision.Behavior); err != nil {
		return Route{}, fmt.Errorf("route %s: %w", revision.Slug, err)
	}
	route.Targets = TargetsFromPublished(targets)
	return route, nil
}

func TargetsFromPublished(targets []PublishedTarget) []Target {
	if len(targets) == 0 {
		return nil
	}
	result := make([]Target, len(targets))
	for i, target := range targets {
		result[i] = Target{
			ID: target.ID, RoutingID: cmp.Or(target.ProviderModelID, target.ID),
			ProviderID: target.ProviderID, ProviderModel: target.ProviderModel,
			Priority: target.Priority, Weight: target.Weight, Timeout: target.TimeoutMS,
			Tags: target.Tags, Shadow: target.Shadow,
		}
	}
	return result
}
