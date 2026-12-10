package providers

import (
	"context"
	"errors"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/plugins"
)

type installedPlugins struct {
	q database.Queryer
}

func (p installedPlugins) Profile(ctx context.Context, digest, profileID string) (*connectors.PluginProfile, error) {
	plugin, err := plugins.Profile(ctx, p.q, digest, profileID)
	if refusal, ok := errors.AsType[*problem.Problem](err); ok {
		return nil, &problem.Problem{Status: refusal.Status, Code: refusal.Code, Detail: refusal.Detail, Field: profileField(refusal.Code)}
	}
	return plugin, err
}

func profileField(code string) string {
	if code == plugins.CodeProfileUnknown {
		return "configuration.profile_id"
	}
	return "configuration.profile_revision"
}
