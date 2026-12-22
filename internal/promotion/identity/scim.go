package identity

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/identity/scim"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
)

type grant = struct {
	Project string                                             `json:"project"`
	Role    contract.ConfigurationSCIMGroupMappingProjectsRole `json:"role"`
}

type group = contract.ConfigurationSCIMGroupMapping

const (
	missingProject = "Every mapped project must exist or be declared."
	invalidName    = "Use unique nonempty group names up to 100 characters."
)

func parseSCIM(fragment nullable.Nullable[[]group]) ([]group, error) {
	entries := fragment.GetOrEmpty()
	if len(entries) > 1000 {
		return nil, problem.Invalid("scim_group_mappings", "At most 1000 group mappings are supported.")
	}
	seen := make(map[string]struct{}, len(entries))
	for _, g := range entries {
		k := promotion.Fold(g.Name)
		if _, dup := seen[k]; dup {
			return nil, problem.Invalid("scim_group_mappings", invalidName)
		}
		seen[k] = struct{}{}
	}
	out := make([]group, len(entries))
	for i, g := range entries {
		if err := validGroup(g); err != nil {
			return nil, err
		}
		out[i] = group{Name: g.Name, Role: g.Role, Projects: g.Projects, AccessScope: cmp.Or(g.AccessScope, contract.ConfigurationSCIMGroupMappingAccessScopeAssigned)}
	}
	return out, nil
}

func validGroup(g group) error {
	role, hasRole := promotion.Present(g.Role)
	switch {
	case problem.ValidateText("name", g.Name, 100) != nil:
		return problem.Invalid("scim_group_mappings", invalidName)
	case g.AccessScope != "" && !g.AccessScope.Valid():
		return problem.Invalid("scim_group_mappings", "Use assigned or global scope.")
	case hasRole && !installationRole(role):
		return problem.Invalid("scim_group_mappings", "Unknown installation role.")
	case len(g.Projects) > 100:
		return problem.Invalid("scim_group_mappings", "At most 100 project grants per group.")
	}
	seen := make(map[string]struct{}, len(g.Projects))
	for _, p := range g.Projects {
		k := promotion.Fold(p.Project)
		if _, dup := seen[k]; dup || invalidGrant(p) {
			return problem.Invalid("scim_group_mappings", "Use unique project names with viewer or manager roles.")
		}
		seen[k] = struct{}{}
	}
	return nil
}

func installationRole(role contract.ConfigurationSCIMGroupMappingRole) bool {
	switch role {
	case contract.ConfigurationSCIMGroupMappingRoleOwner, contract.ConfigurationSCIMGroupMappingRoleOperator,
		contract.ConfigurationSCIMGroupMappingRoleDeveloper, contract.ConfigurationSCIMGroupMappingRoleViewer:
		return true
	}
	return false
}

func invalidGrant(p grant) bool {
	return problem.ValidateText("project", p.Project, 100) != nil || !p.Role.Valid()
}

func readSCIM(ctx context.Context, q database.Queryer) ([]group, error) {
	stored, err := scim.ReadSCIMGroupMappings(ctx, q)
	if err != nil {
		return nil, err
	}
	return promotion.Map(stored, func(mapping scim.SCIMGroupMapping) group {
		return group{
			Name:        mapping.Name,
			Role:        httpkit.Nullable((*contract.ConfigurationSCIMGroupMappingRole)(mapping.Role)),
			AccessScope: contract.ConfigurationSCIMGroupMappingAccessScope(mapping.AccessScope),
			Projects: promotion.Map(mapping.Projects, func(g scim.SCIMProjectGrant) grant {
				return grant{Project: g.Project, Role: contract.ConfigurationSCIMGroupMappingProjectsRole(g.Role)}
			}),
		}
	}), nil
}

func renderSCIM(groups []group) []group {
	return slices.SortedFunc(slices.Values(promotion.Map(groups, func(g group) group {
		return group{Name: g.Name, Role: g.Role, AccessScope: g.AccessScope, Projects: sortedGrants(g.Projects)}
	})), func(a, b group) int { return cmp.Compare(promotion.Fold(a.Name), promotion.Fold(b.Name)) })
}

func sortedGrants(grants []grant) []grant {
	return ptr.NonNil(slices.SortedFunc(slices.Values(grants), func(a, b grant) int {
		return cmp.Compare(promotion.Fold(a.Project), promotion.Fold(b.Project))
	}))
}

func planSCIM(ctx context.Context, q database.Queryer, directory promotion.Directory, d Desired) ([]promotion.Item, error) {
	if len(d.groups) == 0 {
		return nil, nil
	}
	current, err := readSCIM(ctx, q)
	if err != nil {
		return nil, err
	}
	known := func(name string) bool {
		_, exists := directory.ID(name)
		_, declared := d.declared[promotion.Fold(name)]
		return exists || declared
	}
	if slices.ContainsFunc(d.groups, func(g group) bool {
		return slices.ContainsFunc(g.Projects, func(p grant) bool { return !known(p.Project) })
	}) {
		return nil, problem.Invalid("scim_group_mappings", missingProject)
	}
	existing := byName(current)
	return promotion.Map(d.groups, func(g group) promotion.Item {
		stored, exists := existing[promotion.Fold(g.Name)]
		return promotion.Item{
			Kind:   contract.ConfigurationPlanItemKindScimGroupMapping,
			Key:    g.Name,
			Action: promotion.ChangeAction(exists, sameGroup(stored, g)),
			Detail: "Apply group access mapping; directory identities and memberships remain local.",
		}
	}), nil
}

func SCIMApplier(d Desired, deps Deps, directory promotion.Directory) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		if len(d.groups) == 0 {
			return release.Changes{}, nil
		}
		current, err := readSCIM(ctx, tx)
		if err != nil {
			return release.Changes{}, err
		}
		existing := byName(current)
		changed, err := promotion.ApplyEach(d.groups, func(g group) (bool, error) {
			if stored, exists := existing[promotion.Fold(g.Name)]; exists && sameGroup(stored, g) {
				return false, nil
			}
			mapping, err := extension(g, directory)
			if err != nil {
				return false, err
			}
			return true, deps.SCIM.StoreSCIMMapping(ctx, tx, p, g.Name, mapping)
		})
		return release.Changes{Authority: changed}, err
	}
}

func extension(g group, directory promotion.Directory) (scim.SCIMGroupExtension, error) {
	projects, err := promotion.TryMap(g.Projects, func(p grant) (scim.SCIMGroupProjectRef, error) {
		id, ok := directory.ID(p.Project)
		if !ok {
			return scim.SCIMGroupProjectRef{}, problem.Invalid("scim_group_mappings", missingProject)
		}
		return scim.SCIMGroupProjectRef{Value: id, Role: string(p.Role)}, nil
	})
	if err != nil {
		return scim.SCIMGroupExtension{}, err
	}
	role, ok := promotion.Present(g.Role)
	if !ok {
		return scim.SCIMGroupExtension{AccessScope: string(g.AccessScope), Projects: projects}, nil
	}
	roleValue := string(role)
	return scim.SCIMGroupExtension{Role: &roleValue, AccessScope: string(g.AccessScope), Projects: projects}, nil
}

func sameGroup(a, b group) bool {
	roleA, hasA := promotion.Present(a.Role)
	roleB, hasB := promotion.Present(b.Role)
	return a.AccessScope == b.AccessScope && hasA == hasB && roleA == roleB &&
		slices.EqualFunc(sortedGrants(a.Projects), sortedGrants(b.Projects), func(x, y grant) bool {
			return promotion.Fold(x.Project) == promotion.Fold(y.Project) && x.Role == y.Role
		})
}

func byName(groups []group) map[string]group {
	return promotion.Associate(groups, func(g group) (string, group) { return promotion.Fold(g.Name), g })
}
