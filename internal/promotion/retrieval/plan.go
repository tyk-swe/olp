package retrieval

import (
	"context"
	"errors"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/problem"
	apikeys "github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/retrieval"
	"github.com/tyk-swe/olp/internal/routes"
)

const (
	kind         = contract.ConfigurationPlanItemKindRetrievalBinding
	stagedDetail = "Bind the staged destination route target and explicit project-local key grants; queries require a published certified target."
	storedDetail = "Retain immutable revision history, explicit key grants and the configured backend resource; serving still requires a published certified target."
)

var errProjectAbsent = errors.New("retrieval binding project is absent")

type installed struct {
	projects  promotion.Directory
	providers promotion.Directory
}

func Planner(desired Desired) promotion.Planner {
	if len(desired.Bindings) == 0 {
		return promotion.Planner{}
	}
	return promotion.Planner{Plan: func(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]promotion.Item, error) {
		lookup, err := readInstalled(ctx, q, directory)
		if err != nil {
			return nil, err
		}
		return promotion.TryMap(desired.Bindings, func(binding Binding) (promotion.Item, error) {
			return planBinding(ctx, q, lookup, desired.stages[key(binding)], binding)
		})
	}}
}

func Applier(desired Desired, directory promotion.Directory) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		if len(desired.Bindings) == 0 {
			return release.Changes{}, nil
		}
		lookup, err := readInstalled(ctx, tx, directory)
		if err != nil {
			return release.Changes{}, err
		}
		changed, err := promotion.ApplyEach(desired.Bindings, func(binding Binding) (bool, error) { return apply(ctx, tx, p, lookup, binding) })
		return release.Changes{Authority: changed}, err
	}
}

func planBinding(ctx context.Context, q database.Queryer, lookup installed, stage routeStage, binding Binding) (promotion.Item, error) {
	if stage.errorDetail != "" {
		return promotion.Blocker(kind, binding.Name, stage.errorDetail), nil
	}
	if stage.staged {
		return planStaged(ctx, q, lookup.projects, stage, binding)
	}
	return planStored(ctx, q, lookup, binding)
}

func planStaged(ctx context.Context, q database.Queryer, directory promotion.Directory, stage routeStage, binding Binding) (promotion.Item, error) {
	projectID, exists := directory.ID(binding.Project)
	if !exists && (!stage.projectDeclared || len(binding.KeyGrants) > 0) {
		return promotion.Blocker(kind, binding.Name, "Create the destination project and named API-key grants before promoting access."), nil
	}
	for _, name := range binding.KeyGrants {
		ids, err := usableKeys(ctx, q, projectID, name)
		if err != nil {
			return promotion.Item{}, err
		}
		if len(ids) != 1 {
			return promotion.Blocker(kind, binding.Name, "Each grant must resolve to exactly one active destination API key by its project-local name."), nil
		}
	}
	return promotion.Item{Kind: kind, Key: binding.Name, Action: contract.ConfigurationPlanItemActionStage, Detail: stagedDetail}, nil
}

func planStored(ctx context.Context, q database.Queryer, lookup installed, binding Binding) (promotion.Item, error) {
	in, err := resolve(ctx, q, lookup, binding)
	if errors.Is(err, errProjectAbsent) {
		return promotion.Blocker(kind, binding.Name, "Create the destination project and named API-key grants before applying this binding."), nil
	}
	if problem, ok := errors.AsType[*problem.Problem](err); ok {
		return promotion.Blocker(kind, binding.Name, problem.Detail), nil
	}
	if err != nil {
		return promotion.Item{}, err
	}
	current, err := find(ctx, q, in)
	if err != nil {
		return promotion.Item{}, err
	}
	return promotion.Item{Kind: kind, Key: binding.Name, Action: storedAction(current, in), Detail: storedDetail}, nil
}

func apply(ctx context.Context, tx pgx.Tx, p authz.Principal, lookup installed, binding Binding) (bool, error) {
	in, err := resolve(ctx, tx, lookup, binding)
	if err != nil {
		return false, err
	}
	if err := p.Authorize(authz.Configure); err != nil {
		return false, err
	}
	if err := p.Project(&in.ProjectID, authz.Change); err != nil {
		return false, err
	}
	current, err := locked(ctx, tx, in)
	if err != nil {
		return false, err
	}
	if current != nil && reflect.DeepEqual(current.Input, in) {
		return false, nil
	}
	_, err = retrieval.Save(ctx, tx, p.UserID(), current, in)
	return true, err
}

func readInstalled(ctx context.Context, q database.Queryer, directory promotion.Directory) (installed, error) {
	names, err := providers.ReadProviderNames(ctx, q)
	if err != nil {
		return installed{}, err
	}
	return installed{projects: directory, providers: promotion.DirectoryOf(names)}, nil
}

func resolve(ctx context.Context, q database.Queryer, lookup installed, binding Binding) (retrieval.Input, error) {
	projectID, ok := lookup.projects.ID(binding.Project)
	if !ok {
		return retrieval.Input{}, errProjectAbsent
	}
	targets, err := targetIDs(ctx, q, lookup, binding, projectID)
	if err != nil {
		return retrieval.Input{}, err
	}
	if len(targets) != 1 {
		return retrieval.Input{}, problem.Invalid("retrieval_bindings.target_provider", "The destination route must contain exactly one matching provider/resource target.")
	}
	keys, err := keyIDs(ctx, q, projectID, binding.KeyGrants)
	if err != nil {
		return retrieval.Input{}, err
	}
	return retrieval.Input{
		ProjectID: projectID,
		Name:      binding.Name,
		Route:     binding.Route,
		TargetID:  targets[0],
		Backend:   binding.Backend,
		Resource:  binding.Resource,
		Fields:    binding.Fields,
		KeyGrants: append([]string{}, slices.Sorted(slices.Values(keys))...),
		Enabled:   binding.Enabled,
	}, nil
}

func targetIDs(ctx context.Context, q database.Queryer, lookup installed, binding Binding, projectID string) ([]string, error) {
	providerID, ok := lookup.providers.ID(binding.TargetProvider)
	if !ok {
		return nil, nil
	}
	return routes.CurrentTargetIDs(ctx, q, binding.Route, projectID, providerID, binding.Resource)
}

func keyIDs(ctx context.Context, q database.Queryer, projectID string, names []string) ([]string, error) {
	return promotion.TryMap(names, func(name string) (string, error) {
		ids, err := usableKeys(ctx, q, projectID, name)
		if err != nil {
			return "", err
		}
		if len(ids) != 1 {
			return "", problem.Invalid("retrieval_bindings.key_grants", "Each destination grant must resolve to exactly one active API key with the exact project-local name.")
		}
		return ids[0].ID, nil
	})
}

func usableKeys(ctx context.Context, q database.Queryer, projectID, name string) ([]apikeys.NamedKey, error) {
	keys, err := apikeys.ReadKeysNamed(ctx, q, &projectID, name)
	if err != nil {
		return nil, err
	}
	return promotion.Filter(keys, func(key apikeys.NamedKey) bool { return !key.Expired }), nil
}

func storedAction(current *retrieval.Binding, in retrieval.Input) contract.ConfigurationPlanItemAction {
	return promotion.ChangeAction(current != nil, current != nil && reflect.DeepEqual(current.Input, in))
}

func find(ctx context.Context, q database.Queryer, in retrieval.Input) (*retrieval.Binding, error) {
	current, err := retrieval.Find(ctx, q, in.ProjectID, in.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return current, err
}

func locked(ctx context.Context, tx pgx.Tx, in retrieval.Input) (*retrieval.Binding, error) {
	current, err := find(ctx, tx, in)
	if err != nil || current == nil {
		return nil, err
	}
	return retrieval.Load(ctx, tx, current.ID, true)
}
