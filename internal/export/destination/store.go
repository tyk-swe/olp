package destination

import (
	"context"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type Filter struct {
	Project *string                                        `json:"project,omitempty"`
	Route   *string                                        `json:"route,omitempty"`
	Outcome *contract.CreateExportSinkRequestFilterOutcome `json:"outcome,omitempty"`
}

const sinkProjectSQL = `SELECT project_id::text FROM olp.export_sinks WHERE id=$1`

func SinkProject(ctx context.Context, q database.Queryer, id string) (*string, error) {
	var projectID *string
	err := q.QueryRow(ctx, sinkProjectSQL, id).Scan(&projectID)
	return projectID, database.NotFoundOr(err)
}

func ReadCredential(ctx context.Context, q secrets.RowQuerier, keys *secrets.KeyRing, installation string, id *string) ([]byte, error) {
	if id == nil {
		return nil, nil
	}
	return keys.Read(ctx, q, installation, *id, secrets.SinkCredential)
}

func RouteProject(ctx context.Context, q database.Queryer, slug string) (*string, error) {
	var project *string
	err := q.QueryRow(ctx, `SELECT project_id::text FROM olp.routes WHERE slug=$1 FOR SHARE`, slug).Scan(&project)
	return project, err
}
