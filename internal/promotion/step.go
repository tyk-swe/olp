package promotion

import (
	"context"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
)

type Planner struct {
	Claims    []Claim
	Authorize func(context.Context, database.Queryer, authz.Principal, Directory) error
	Plan      func(context.Context, database.Queryer, Directory) ([]Item, error)
}

type Applier func(context.Context, pgx.Tx, authz.Principal) (release.Changes, error)

func Configure(apply func(context.Context, pgx.Tx, authz.Principal) error) Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		return release.Changes{}, apply(ctx, tx, p)
	}
}

func Apply(ctx context.Context, tx pgx.Tx, p authz.Principal, steps ...Applier) (release.Changes, error) {
	var changes release.Changes
	for _, step := range steps {
		next, err := step(ctx, tx, p)
		if err != nil {
			return release.Changes{}, err
		}
		changes = changes.Merge(next)
	}
	return changes, nil
}

func ApplyEach[T any](items []T, apply func(T) (bool, error)) (bool, error) {
	var changed bool
	for _, item := range items {
		updated, err := apply(item)
		if err != nil {
			return false, err
		}
		changed = changed || updated
	}
	return changed, nil
}

type Names struct {
	projects, providers, organizations map[string]bool
}

func NamesOf(document contract.ConfigurationDocument) Names {
	return Names{
		projects:      folded(document.Projects, func(entry contract.ConfigurationProjectEntry) string { return entry.Name }),
		providers:     folded(document.Providers, func(entry contract.ConfigurationProviderEntry) string { return entry.Name }),
		organizations: folded(ptr.Value(document.Organizations), func(entry contract.ConfigurationOrganizationEntry) string { return entry.Name }),
	}
}

func (n Names) Project(name string) bool      { return n.projects[Fold(name)] }
func (n Names) Provider(name string) bool     { return n.providers[Fold(name)] }
func (n Names) Organization(name string) bool { return n.organizations[Fold(name)] }

func Fold(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func Trimmed(value *string) *string {
	if value == nil {
		return nil
	}
	return new(strings.TrimSpace(*value))
}

func folded[T any](entries []T, name func(T) string) map[string]bool {
	out := make(map[string]bool, len(entries))
	for _, entry := range entries {
		out[Fold(name(entry))] = true
	}
	return out
}

func ValidLabel(value string) bool {
	length := utf8.RuneCountInString(value)
	return utf8.ValidString(value) && length >= 1 && length <= 100 && !strings.ContainsFunc(value, unicode.IsControl)
}

func ChangeAction(exists, same bool) contract.ConfigurationPlanItemAction {
	switch {
	case !exists:
		return contract.ConfigurationPlanItemActionCreate
	case same:
		return contract.ConfigurationPlanItemActionReuse
	default:
		return contract.ConfigurationPlanItemActionReplace
	}
}

func UnknownProject(name string) error {
	return problem.Fail(http.StatusConflict, "project_unknown", "Project "+name+" is not in the destination.")
}

func UnknownOrganization(name string) error {
	return problem.Fail(http.StatusConflict, "organization_unknown", "Organization "+name+" is not in the destination.")
}

func UnknownProvider(name string) error {
	return problem.Fail(http.StatusConflict, "provider_unknown", "Provider "+name+" is not in the destination.")
}

type Directory struct {
	ids   map[string]string
	names map[string]string
}

func DirectoryOf(names map[string]string) Directory {
	ids := make(map[string]string, len(names))
	for id, name := range names {
		ids[Fold(name)] = id
	}
	return Directory{ids: ids, names: names}
}

func (d Directory) ID(name string) (string, bool) {
	id, ok := d.ids[Fold(name)]
	return id, ok
}

func (d Directory) Name(id string) (string, bool) {
	name, ok := d.names[id]
	return name, ok
}
