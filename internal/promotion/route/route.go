package route

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	maxRoutes  = 10000
	maxTargets = 64
)

type Target struct {
	Provider      string          `json:"provider"`
	ProviderModel string          `json:"provider_model"`
	Priority      int             `json:"priority"`
	Weight        int64           `json:"weight"`
	TimeoutMS     int             `json:"timeout_ms"`
	Tags          []string        `json:"tags,omitempty"`
	Shadow        *routing.Shadow `json:"shadow,omitempty"`
}

type Route struct {
	routing.Behavior
	Slug                 string          `json:"slug"`
	Project              *string         `json:"project"`
	Operations           []string        `json:"operations"`
	OverallTimeoutMS     int             `json:"overall_timeout_ms"`
	MaxAttempts          int             `json:"max_attempts"`
	Targets              []Target        `json:"targets"`
	RoutingPolicy        *routing.Policy `json:"routing_policy"`
	Fidelity             json.RawMessage `json:"fidelity,omitempty"`
	ExposeUpstreamModels bool            `json:"expose_upstream_models,omitempty"`
	Retired              bool            `json:"retired,omitempty"`
}

type Configuration struct {
	Routes []Route
}

type Desired struct {
	Configuration
	groups []group
}

type provider struct {
	name    string
	project *string
	models  []string
}

func Parse(document contract.ConfigurationDocument) (Desired, error) {
	if len(document.Routes) > maxRoutes {
		return Desired{}, problem.Invalid("routes", "Declare at most "+strconv.Itoa(maxRoutes)+" routes.")
	}
	for _, entry := range document.Routes {
		if policy, ok := promotion.Present(entry.RoutingPolicy); ok {
			if err := validatePolicyMembers(policy); err != nil {
				return Desired{}, err
			}
		}
	}
	declared, err := promotion.Convert[[]Route](document.Routes)
	if err != nil {
		return Desired{}, err
	}
	parsed := promotion.Map(declared, trimmed)
	providers := declaredProviders(document.Providers)
	seen := make(map[string]struct{}, len(parsed))
	for i, r := range parsed {
		_, duplicate := seen[r.Slug]
		seen[r.Slug] = struct{}{}
		if err := validate(i, r, duplicate, providers); err != nil {
			return Desired{}, err
		}
	}
	return Desired{Configuration: Configuration{Routes: parsed}, groups: groupsOf(document.Projects)}, nil
}

func trimmed(r Route) Route {
	return Route{
		Behavior: r.Behavior, Slug: strings.TrimSpace(r.Slug), Project: promotion.Trimmed(r.Project), Operations: r.Operations,
		OverallTimeoutMS: r.OverallTimeoutMS, MaxAttempts: r.MaxAttempts, RoutingPolicy: r.RoutingPolicy,
		Fidelity: r.Fidelity, ExposeUpstreamModels: r.ExposeUpstreamModels, Retired: r.Retired,
		Targets: promotion.Map(r.Targets, func(t Target) Target {
			return Target{Provider: strings.TrimSpace(t.Provider), ProviderModel: strings.TrimSpace(t.ProviderModel), Priority: t.Priority, Weight: t.Weight, TimeoutMS: t.TimeoutMS, Tags: t.Tags, Shadow: t.Shadow}
		}),
	}
}

func declaredProviders(entries []contract.ConfigurationProviderEntry) map[string]provider {
	return promotion.Index(promotion.Map(entries, func(e contract.ConfigurationProviderEntry) provider {
		return provider{
			name:    strings.ToLower(strings.TrimSpace(e.Name)),
			project: promotion.Trimmed(httpkit.Pointer(e.Project)),
			models:  promotion.Map(e.Models, func(m contract.ConfigurationModelEntry) string { return strings.TrimSpace(m.UpstreamModel) }),
		}
	}), func(p provider) string { return p.name })
}

func validate(i int, r Route, duplicate bool, providers map[string]provider) error {
	prefix := "routes." + strconv.Itoa(i)
	fidelity, err := routing.DeclaredFidelity(r.Fidelity, r.Operations, r.Passthrough != nil)
	if err != nil {
		return problem.Invalid(prefix+".fidelity", err.Error())
	}
	if err := (routing.Route{Fidelity: fidelity, Behavior: r.Behavior}).ValidateCaching(); err != nil {
		return problem.Invalid(prefix+".cache", err.Error())
	}
	if duplicate {
		return problem.Invalid(prefix+".slug", "Route slugs must be unique.")
	}
	if !ids.ValidRouteSlug(r.Slug) {
		return problem.Invalid(prefix+".slug", "Use 1-128 letters, digits, dots, underscores, colons, @, or hyphens, starting with a letter or digit.")
	}
	if len(r.Targets) > maxTargets {
		return problem.Invalid(prefix+".targets", "Declare at most "+strconv.Itoa(maxTargets)+" targets per route.")
	}
	if r.Project != nil {
		if err := problem.ValidateText(prefix+".project", *r.Project, 100); err != nil {
			return err
		}
	}
	if r.RoutingPolicy != nil {
		if err := r.RoutingPolicy.Validate(); err != nil {
			return err
		}
	}
	tagged := func(tag string) bool {
		return slices.ContainsFunc(r.Targets, func(t Target) bool { return t.Shadow == nil && slices.Contains(t.Tags, tag) })
	}
	if err := r.Behavior.Validate(r.Slug, tagged); err != nil {
		return err
	}
	if err := validatePassthrough(r, fidelity); err != nil {
		return err
	}
	for j, t := range r.Targets {
		if err := validateTarget(prefix, j, t, r.Project, providers); err != nil {
			return err
		}
	}
	return nil
}

func validatePassthrough(r Route, fidelity routing.RouteFidelity) error {
	route := routing.Route{
		Slug: r.Slug, Operations: r.Operations, OverallTimeout: int64(r.OverallTimeoutMS), MaxAttempts: r.MaxAttempts, Fidelity: fidelity, Behavior: r.Behavior,
		Targets: promotion.Map(r.Targets, func(t Target) routing.Target {
			return routing.Target{ProviderModel: t.ProviderModel, Priority: t.Priority, Weight: t.Weight, Timeout: int64(t.TimeoutMS), Tags: t.Tags, Shadow: t.Shadow}
		}),
	}
	if err := route.ValidatePassthrough(); err != nil {
		return routes.PassthroughAccessError(err)
	}
	return nil
}

func validateTarget(prefix string, j int, t Target, project *string, providers map[string]provider) error {
	field, index := prefix+".targets."+strconv.Itoa(j), strconv.Itoa(j)
	declared, ok := providers[strings.ToLower(t.Provider)]
	if !ok {
		return problem.Invalid(field+".provider", "Target "+index+" names a provider the document does not declare.")
	}
	if !slices.Contains(declared.models, t.ProviderModel) {
		return problem.Invalid(field+".provider_model", "Target "+index+" names a model the provider does not declare.")
	}
	if declared.project != nil && !strings.EqualFold(ptr.Value(project), *declared.project) {
		return problem.Fail(422, "target_project_mismatch", "Target "+index+" belongs to a different project than the route.")
	}
	return nil
}

func Render(c Configuration) ([]contract.ConfigurationRouteEntry, error) {
	sorted := slices.SortedFunc(slices.Values(c.Routes), func(a, b Route) int { return strings.Compare(a.Slug, b.Slug) })
	converted, err := promotion.Convert[[]contract.ConfigurationRouteEntry](sorted)
	if err != nil {
		return nil, err
	}
	return ptr.NonNil(converted), nil
}

func validatePolicyMembers(policy contract.RoutingPolicy) error {
	if _, err := promotion.ConvertUnique[*routing.Preferences](policy.Constraints); err != nil {
		return err
	}
	_, err := promotion.ConvertUnique[*routing.Preferences](policy.Defaults)
	return err
}

type group struct {
	project string
	members []string
}

func groupsOf(entries []contract.ConfigurationProjectEntry) []group {
	var groups []group
	for _, entry := range entries {
		project := strings.TrimSpace(entry.Name)
		for _, members := range entry.RouteGroups.GetOrEmpty() {
			groups = append(groups, group{project: project, members: members})
		}
	}
	return groups
}

func checkGroups(ctx context.Context, q database.Queryer, directory promotion.Directory, groups []group) error {
	for _, g := range groups {
		owners, err := routes.SlugProjectIDs(ctx, q, g.members)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(owners, func(id *string) bool { return !ownedBy(directory, id, g.project) }) {
			return problem.Invalid("route_groups", "Group routes must belong to their project.")
		}
	}
	return nil
}

func ownedBy(directory promotion.Directory, projectID *string, name string) bool {
	owner := projectName(directory, projectID)
	return owner != nil && strings.EqualFold(*owner, name)
}

func GroupApplier(desired Desired, directory promotion.Directory) promotion.Applier {
	return promotion.Configure(func(ctx context.Context, tx pgx.Tx, _ authz.Principal) error {
		return checkGroups(ctx, tx, directory, desired.groups)
	})
}
