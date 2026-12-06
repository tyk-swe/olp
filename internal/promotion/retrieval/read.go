package retrieval

import (
	"context"
	"fmt"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	apikeys "github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/resources/retrieval"
)

func Read(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]Binding, error) {
	stored, err := retrieval.List(ctx, q)
	if err != nil {
		return nil, err
	}
	providerNames, err := providers.ReadProviderNames(ctx, q)
	if err != nil {
		return nil, err
	}
	return promotion.TryMap(stored, func(binding retrieval.Binding) (Binding, error) {
		return exported(ctx, q, directory, providerNames, binding)
	})
}

func exported(ctx context.Context, q database.Queryer, directory promotion.Directory, providerNames map[string]string, binding retrieval.Binding) (Binding, error) {
	projectName, ok := directory.Name(binding.ProjectID)
	if !ok {
		return Binding{}, fmt.Errorf("retrieval binding %s belongs to an unknown project", binding.ID)
	}
	provider, ok := providerNames[binding.ProviderID]
	if !ok {
		return Binding{}, fmt.Errorf("retrieval binding %s targets an unknown provider", binding.ID)
	}
	keys, err := promotion.TryMap(binding.KeyGrants, func(id string) (string, error) {
		key, found, err := apikeys.ReadAPIKey(ctx, q, id)
		if err != nil {
			return "", err
		}
		if !found || key.Revoked || key.Expired || ptr.Value(key.ProjectID) != binding.ProjectID {
			return "", problem.Invalid("retrieval_bindings.key_grants", "Remove inactive API-key grants before exporting retrieval bindings.")
		}
		return key.Name, nil
	})
	if err != nil {
		return Binding{}, err
	}
	return Binding{
		Project:        projectName,
		Name:           binding.Name,
		Route:          binding.Route,
		TargetProvider: provider,
		Backend:        binding.Backend,
		Resource:       binding.Resource,
		Fields:         binding.Fields,
		KeyGrants:      keys,
		Enabled:        binding.Enabled,
	}, nil
}
