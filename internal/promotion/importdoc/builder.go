package importdoc

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/oapi-codegen/nullable"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

// ProviderSpec describes a resolved upstream provider to register on a Builder.
type ProviderSpec struct {
	BaseName             string
	Kind                 connectors.Kind
	AuthMode             connectors.AuthMode
	Endpoint             string
	CloudRegion          string
	CloudProject         string
	Deployment           string
	APIVersion           string
	SourceEnv            string
	InlineSecretStripped bool
}

// Provider represents a deduplicated provider registered on a Builder.
type Provider struct {
	Name                 string
	AuthMode             connectors.AuthMode
	Models               map[string]contract.ConfigurationModelEntry
	kind                 connectors.Kind
	endpoint             string
	cloudRegion          string
	cloudProject         string
	deployment           string
	apiVersion           string
	sourceEnv            string
	inlineSecretStripped bool
}

// AddModel registers an enabled upstream model entry on the provider.
func (p *Provider) AddModel(upstreamModel string) {
	p.Models[upstreamModel] = contract.ConfigurationModelEntry{
		Capabilities:  []contract.ConfigurationCapabilityEntry{},
		DisplayName:   upstreamModel,
		Enabled:       true,
		UpstreamModel: upstreamModel,
	}
}

// Route describes a route being assembled for an imported ConfigurationDocument.
type Route struct {
	Slug             string
	Operations       []string
	OverallTimeoutMS int32
	MaxAttempts      int32
	Retry            *contract.RouteRetry
	Targets          []contract.ConfigurationRouteTarget
	Fallbacks        []contract.RouteFallback
}

// CredentialSlot describes a required credential slot produced during import.
type CredentialSlot struct {
	CredentialRef        string
	InlineSecretStripped bool
	Provider             string
	SourceEnv            *string
}

type providerKey struct {
	kind         connectors.Kind
	authMode     connectors.AuthMode
	endpoint     string
	cloudRegion  string
	cloudProject string
	deployment   string
	apiVersion   string
	credIdentity string
}

// Builder deduplicates providers, allocates unique route slugs, and assembles
// a secret-free OpenLLMProxy ConfigurationDocument v2.
type Builder struct {
	providers     []*Provider
	providerByKey map[providerKey]*Provider
	usedProviders map[string]int

	routes    []*Route
	usedSlugs map[string]struct{}
}

// NewBuilder returns an initialized import document builder.
func NewBuilder() *Builder {
	return &Builder{
		providerByKey: make(map[providerKey]*Provider),
		usedProviders: make(map[string]int),
		usedSlugs:     make(map[string]struct{}),
	}
}

// EnsureProvider returns an existing provider matching spec or registers a new
// one with a 90-character base name cap and collision suffixing.
func (b *Builder) EnsureProvider(spec ProviderSpec) *Provider {
	credID := spec.SourceEnv
	if credID == "" && spec.InlineSecretStripped {
		credID = "__inline__"
	}
	key := providerKey{
		kind:         spec.Kind,
		authMode:     spec.AuthMode,
		endpoint:     spec.Endpoint,
		cloudRegion:  spec.CloudRegion,
		cloudProject: spec.CloudProject,
		deployment:   spec.Deployment,
		apiVersion:   spec.APIVersion,
		credIdentity: credID,
	}
	if existing, ok := b.providerByKey[key]; ok {
		if spec.InlineSecretStripped {
			existing.inlineSecretStripped = true
		}
		return existing
	}

	base := spec.BaseName
	if len(base) > 90 {
		base = base[:90]
	}
	count := b.usedProviders[base]
	b.usedProviders[base] = count + 1
	name := base
	if count > 0 {
		name = fmt.Sprintf("%s-%d", base, count+1)
	}

	p := &Provider{
		Name:                 name,
		AuthMode:             spec.AuthMode,
		Models:               make(map[string]contract.ConfigurationModelEntry),
		kind:                 spec.Kind,
		endpoint:             spec.Endpoint,
		cloudRegion:          spec.CloudRegion,
		cloudProject:         spec.CloudProject,
		deployment:           spec.Deployment,
		apiVersion:           spec.APIVersion,
		sourceEnv:            spec.SourceEnv,
		inlineSecretStripped: spec.InlineSecretStripped,
	}
	b.providers = append(b.providers, p)
	b.providerByKey[key] = p
	return p
}

// AllocateRouteSlug sanitizes raw into a valid route slug, appends a numeric
// suffix on collision within the 128-character limit, and reports whether raw
// required sanitization.
func (b *Builder) AllocateRouteSlug(raw string) (slug string, normalized bool) {
	baseSlug := SanitizeRouteSlug(raw)
	normalized = baseSlug != raw
	slug = baseSlug
	for n := 2; ; n++ {
		if _, exists := b.usedSlugs[slug]; !exists {
			break
		}
		suffix := "-" + strconv.Itoa(n)
		if len(baseSlug)+len(suffix) > 128 {
			slug = baseSlug[:128-len(suffix)] + suffix
		} else {
			slug = baseSlug + suffix
		}
	}
	b.usedSlugs[slug] = struct{}{}
	return slug, normalized
}

// AddRoute appends a route to the builder.
func (b *Builder) AddRoute(route *Route) {
	b.routes = append(b.routes, route)
}

// RouteCount returns the number of routes currently registered on the builder.
func (b *Builder) RouteCount() int {
	return len(b.routes)
}

// Build assembles the sorted ConfigurationDocument v2 and required credential slots.
func (b *Builder) Build() (contract.ConfigurationDocument, []CredentialSlot) {
	sortedProviders := slices.Clone(b.providers)
	slices.SortFunc(sortedProviders, func(a, b *Provider) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.Name, b.Name))
	})

	providers := make([]contract.ConfigurationProviderEntry, 0, len(sortedProviders))
	credentials := make([]CredentialSlot, 0, len(sortedProviders))

	for _, pb := range sortedProviders {
		profileID, profileRev := connectors.ProfileDefaults(pb.kind, "", "")
		cfg := contract.ProviderConfiguration{
			Kind:            contract.ProviderKind(pb.kind),
			AuthMode:        contract.ProviderAuthMode(pb.AuthMode),
			ProfileId:       profileID,
			ProfileRevision: profileRev,
		}
		if pb.endpoint != "" {
			cfg.Endpoint = nullable.NewNullableWithValue(pb.endpoint)
		}
		if pb.cloudRegion != "" {
			cfg.CloudRegion = nullable.NewNullableWithValue(pb.cloudRegion)
		}
		if pb.cloudProject != "" {
			cfg.CloudProject = nullable.NewNullableWithValue(pb.cloudProject)
		}
		if pb.deployment != "" {
			cfg.Deployment = nullable.NewNullableWithValue(pb.deployment)
		}
		if pb.apiVersion != "" {
			cfg.ApiVersion = nullable.NewNullableWithValue(pb.apiVersion)
		}

		models := make([]contract.ConfigurationModelEntry, 0, len(pb.Models))
		for _, m := range pb.Models {
			models = append(models, m)
		}
		slices.SortFunc(models, func(a, b contract.ConfigurationModelEntry) int {
			return cmp.Compare(a.UpstreamModel, b.UpstreamModel)
		})

		slot := contract.ConfigurationSlotEntry{
			Name:      "primary",
			IsDefault: true,
			Enabled:   true,
			Position:  0,
			Priority:  0,
			Weight:    1,
			Limits: contract.ConfigurationSlotLimits{
				MaxConcurrency:    nullable.NewNullNullable[int64](),
				RequestsPerMinute: nullable.NewNullNullable[int64](),
				TokensPerMinute:   nullable.NewNullNullable[int64](),
			},
			Restrictions: contract.ConfigurationSlotRestrictions{
				AllowedApiKeys: []string{},
				AllowedModels:  []string{},
				AllowedRoutes:  []string{},
			},
		}
		if connectors.SecretRequired(pb.AuthMode) {
			ref := pb.Name + "/primary"
			slot.CredentialRef = nullable.NewNullableWithValue(ref)
			cred := CredentialSlot{
				CredentialRef:        ref,
				Provider:             pb.Name,
				InlineSecretStripped: pb.inlineSecretStripped,
			}
			if pb.sourceEnv != "" {
				env := pb.sourceEnv
				cred.SourceEnv = &env
			}
			credentials = append(credentials, cred)
		} else {
			slot.CredentialRef = nullable.NewNullNullable[string]()
		}

		providers = append(providers, contract.ConfigurationProviderEntry{
			Name:          pb.Name,
			Project:       nullable.NewNullNullable[string](),
			Configuration: cfg,
			Models:        models,
			Slots:         []contract.ConfigurationSlotEntry{slot},
		})
	}

	sortedRoutes := slices.Clone(b.routes)
	slices.SortFunc(sortedRoutes, func(a, b *Route) int {
		return cmp.Compare(a.Slug, b.Slug)
	})

	routes := make([]contract.ConfigurationRouteEntry, 0, len(sortedRoutes))
	for _, rb := range sortedRoutes {
		entry := contract.ConfigurationRouteEntry{
			Slug:             rb.Slug,
			Project:          nullable.NewNullNullable[string](),
			Operations:       rb.Operations,
			OverallTimeoutMs: rb.OverallTimeoutMS,
			MaxAttempts:      rb.MaxAttempts,
			Retry:            rb.Retry,
			RoutingPolicy:    nullable.NewNullNullable[contract.RoutingPolicy](),
			Targets:          rb.Targets,
		}
		if len(rb.Fallbacks) > 0 {
			fb := rb.Fallbacks
			entry.Fallbacks = &fb
		}
		routes = append(routes, entry)
	}

	return contract.ConfigurationDocument{
		ApiVersion: contract.ConfigurationDocumentApiVersionOpenllmproxyDevconfigv2,
		Projects:   []contract.ConfigurationProjectEntry{},
		Providers:  providers,
		Routes:     routes,
		Pricing:    nullable.NewNullNullable[contract.ConfigurationPricingEntry](),
	}, credentials
}

// SanitizeName normalizes an arbitrary provider name into a lowercase
// alphanumeric slug separated by single hyphens, falling back to "provider".
func SanitizeName(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if out == "" {
		return "provider"
	}
	return out
}

// SanitizeRouteSlug normalizes an arbitrary route identifier into a valid
// OpenLLMProxy route slug of at most 128 characters, falling back to "route".
func SanitizeRouteSlug(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if ids.ValidRouteSlug(trimmed) {
		return trimmed
	}
	var b strings.Builder
	for _, r := range trimmed {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '.' || r == '_' || r == ':' || r == '@' || r == '-':
			if b.Len() > 0 {
				b.WriteRune(r)
			}
		default:
			if b.Len() > 0 {
				b.WriteByte('-')
			}
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if len(out) > 128 {
		out = out[:128]
	}
	if !ids.ValidRouteSlug(out) {
		return "route"
	}
	return out
}
