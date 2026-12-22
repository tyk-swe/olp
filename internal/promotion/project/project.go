package project

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/routes/catalog"
)

const maxProjects = 100

type Project struct {
	Name                string                       `json:"name"`
	Organization        *string                      `json:"organization,omitempty"`
	EndUserDefaults     *authority.AdmissionLimits   `json:"end_user_defaults,omitempty"`
	EndUserTemplate     *string                      `json:"end_user_limit_template,omitempty"`
	Attribution         *attribution.Policy          `json:"attribution_policy,omitempty"`
	RouteGroups         authority.RouteGroups        `json:"route_groups,omitempty"`
	Budget              *authority.BudgetPolicy      `json:"budget,omitempty"`
	Templates           *authority.LimitTemplates    `json:"limit_templates,omitempty"`
	AttributionBudgets  authority.AttributionBudgets `json:"attribution_budgets,omitempty"`
	PublicCatalog       bool                         `json:"public_catalog,omitempty"`
	PublicCatalogPrices bool                         `json:"public_catalog_prices,omitempty"`
}

func Parse(document contract.ConfigurationDocument) ([]Project, error) {
	if len(document.Projects) > maxProjects {
		return nil, problem.Invalid("projects", "Declare at most 100 projects.")
	}
	declared, err := promotion.Convert[[]Project](document.Projects)
	if err != nil {
		return nil, err
	}
	normalized, err := promotion.TryMap(declared, Project.normalized)
	if err != nil {
		return nil, err
	}
	if err := validate(normalized, document.Routes); err != nil {
		return nil, err
	}
	return slices.SortedFunc(slices.Values(normalized), byName), nil
}

func Render(projects []Project) ([]contract.ConfigurationProjectEntry, error) {
	return promotion.Convert[[]contract.ConfigurationProjectEntry](ptr.NonNil(slices.SortedFunc(slices.Values(projects), byName)))
}

func (p Project) normalized() (Project, error) {
	budget, err := p.Budget.Normalized()
	if err != nil {
		return Project{}, err
	}
	attributionBudgets, err := p.AttributionBudgets.Normalized()
	if err != nil {
		return Project{}, err
	}
	var templates *authority.LimitTemplates
	if p.Templates != nil {
		normalized, err := p.Templates.Normalized()
		if err != nil {
			return Project{}, err
		}
		templates = &normalized
	}
	var endUserDefaults *authority.AdmissionLimits
	if p.EndUserDefaults != nil {
		normalized, err := p.EndUserDefaults.Normalized()
		if err != nil {
			return Project{}, err
		}
		endUserDefaults = &normalized
	}
	return Project{
		Name:                strings.TrimSpace(p.Name),
		Organization:        promotion.Trimmed(p.Organization),
		EndUserDefaults:     endUserDefaults,
		EndUserTemplate:     p.EndUserTemplate,
		Attribution:         p.Attribution,
		RouteGroups:         sortedGroups(p.RouteGroups),
		Budget:              authority.NormalizedBudget(budget),
		Templates:           templates,
		AttributionBudgets:  attributionBudgets,
		PublicCatalog:       p.PublicCatalog,
		PublicCatalogPrices: p.PublicCatalogPrices,
	}, nil
}

func validate(projects []Project, routes []contract.ConfigurationRouteEntry) error {
	seen := make(map[string]struct{}, len(projects))
	for i, project := range projects {
		if err := project.validate(routes); err != nil {
			return err
		}
		field := "projects." + strconv.Itoa(i) + ".name"
		if err := problem.ValidateText(field, project.Name, 100); err != nil {
			return err
		}
		key := strings.ToLower(project.Name)
		if _, dup := seen[key]; dup {
			return problem.Invalid(field, "Project names must be unique.")
		}
		seen[key] = struct{}{}
	}
	return nil
}

func (p Project) validate(routes []contract.ConfigurationRouteEntry) error {
	if p.EndUserTemplate != nil && !ids.ValidRouteSlug(*p.EndUserTemplate) {
		return problem.Invalid("end_user_limit_template", "Use a valid template name.")
	}
	if err := p.RouteGroups.Validate(); err != nil {
		return err
	}
	if slices.ContainsFunc(routes, p.foreignMember) {
		return foreignRoutes()
	}
	if p.Attribution != nil && p.Attribution.Validate() != nil {
		return problem.Invalid("projects.attribution_policy", "Use at most four distinct valid attribution labels.")
	}
	return nil
}

func (p Project) foreignMember(route contract.ConfigurationRouteEntry) bool {
	owner, owned := promotion.Present(route.Project)
	return (!owned || !strings.EqualFold(strings.TrimSpace(owner), p.Name)) && p.groups(strings.TrimSpace(route.Slug))
}

func (p Project) groups(slug string) bool {
	for _, members := range p.RouteGroups {
		if slices.Contains(members, slug) {
			return true
		}
	}
	return false
}

func sortedGroups(groups authority.RouteGroups) authority.RouteGroups {
	if groups == nil {
		return nil
	}
	return promotion.MapValues(groups, sortedMembers)
}

func sortedMembers(members []string) []string {
	if members == nil {
		return nil
	}
	return ptr.NonNil(slices.Sorted(slices.Values(members)))
}

func byName(a, b Project) int {
	return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.Name, b.Name))
}

type Current struct {
	ID           string
	Name         string
	Organization *string
	Policies     projects.Policies
	Catalog      catalog.Publication
}

type State struct {
	projects []Current
	byName   map[string]Current
}

func Read(ctx context.Context, q database.Queryer) (State, error) {
	stored, err := projects.ReadProjectPolicies(ctx, q)
	if err != nil {
		return State{}, err
	}
	publications, err := catalog.ReadPublications(ctx, q)
	if err != nil {
		return State{}, err
	}
	current := promotion.Map(stored, func(project projects.ProjectPolicies) Current {
		return Current{ID: project.ID, Name: project.Name, Organization: project.Organization, Policies: project.Policies, Catalog: publications[project.ID]}
	})
	sorted := slices.SortedFunc(slices.Values(current), func(a, b Current) int { return byName(Project{Name: a.Name}, Project{Name: b.Name}) })
	return State{projects: sorted, byName: promotion.Index(sorted, func(project Current) string { return strings.ToLower(project.Name) })}, nil
}

func (s State) Project(name string) (Current, bool) {
	current, ok := s.byName[strings.ToLower(name)]
	return current, ok
}

func (s State) Projects() []Project {
	return promotion.Map(s.projects, Current.exported)
}

func (c Current) exported() Project {
	return Project{
		Name:                c.Name,
		Organization:        c.Organization,
		EndUserDefaults:     defaults(c.Policies.EndUser),
		EndUserTemplate:     template(c.Policies.EndUser),
		Attribution:         c.Policies.Attribution,
		RouteGroups:         sortedGroups(c.Policies.RouteGroups),
		Budget:              c.Policies.Budget,
		Templates:           templates(c.Policies.Templates),
		AttributionBudgets:  c.Policies.AttributionBudgets,
		PublicCatalog:       c.Catalog.Enabled,
		PublicCatalogPrices: c.Catalog.PricesPublic,
	}
}

func defaults(policy *authority.EndUserPolicy) *authority.AdmissionLimits {
	if policy == nil {
		return nil
	}
	return &policy.Defaults
}

func template(policy *authority.EndUserPolicy) *string {
	if policy == nil {
		return nil
	}
	return policy.LimitTemplate
}

func templates(current authority.LimitTemplates) *authority.LimitTemplates {
	if len(current) == 0 {
		return nil
	}
	return &current
}

func ReadDirectory(ctx context.Context, q database.Queryer) (promotion.Directory, error) {
	names, err := projects.ReadProjectNames(ctx, q)
	if err != nil {
		return promotion.Directory{}, err
	}
	return promotion.DirectoryOf(names), nil
}
