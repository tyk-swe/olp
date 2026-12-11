package retrieval

import (
	"context"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/retrieval"
)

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

func locked(ctx context.Context, tx pgx.Tx, in retrieval.Input) (*retrieval.Binding, error) {
	current, err := find(ctx, tx, in)
	if err != nil || current == nil {
		return nil, err
	}
	return retrieval.Load(ctx, tx, current.ID, true)
}
