package publications

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type RevisionSummary struct {
	ID            string         `json:"id"`
	PublicationID string         `json:"publication_id"`
	Digest        string         `json:"digest"`
	CreatedBy     string         `json:"created_by"`
	CreatedAt     time.Time      `json:"created_at"`
	Current       bool           `json:"current"`
	Labels        []string       `json:"labels"`
	LabelWeights  map[string]int `json:"label_weights,omitempty"`
}

func ListRevisions(ctx context.Context, q database.Queryer, publicationID, before string, limit int) ([]RevisionSummary, error) {
	rows, err := q.Query(ctx, `SELECT v.id::text,v.publication_id::text,v.digest,v.created_by::text,v.created_at,COALESCE(p.latest_revision_id=v.id,false),COALESCE((SELECT array_agg(label ORDER BY label) FROM olp.prompt_labels WHERE publication_id=p.id AND revision_id=v.id),'{}'::text[]),COALESCE((SELECT jsonb_object_agg(label,weight) FROM olp.prompt_labels WHERE publication_id=p.id AND revision_id=v.id),'{}'::jsonb) FROM olp.agent_publication_revisions v JOIN olp.agent_publications p ON p.id=v.publication_id WHERE v.publication_id=$1 AND v.id<$2 ORDER BY v.id DESC LIMIT $3`, publicationID, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RevisionSummary, error) {
		var item RevisionSummary
		scanErr := row.Scan(&item.ID, &item.PublicationID, &item.Digest, &item.CreatedBy, &item.CreatedAt, &item.Current, &item.Labels, &item.LabelWeights)
		if item.Labels == nil {
			item.Labels = []string{}
		}
		return item, scanErr
	})
	if err != nil {
		return nil, err
	}
	return items, rows.Err()
}

func RevisionDefinitions(ctx context.Context, q database.Queryer, publicationID string) ([]agent.Draft, error) {
	rows, err := q.Query(ctx, `SELECT definition FROM olp.agent_publication_revisions WHERE publication_id=$1`, publicationID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[agent.Draft])
}

func RevisionIDByDigest(ctx context.Context, q database.Queryer, publicationID, digest string) (string, bool, error) {
	var id string
	err := q.QueryRow(ctx, `SELECT id::text FROM olp.agent_publication_revisions WHERE publication_id=$1 AND digest=$2`, publicationID, digest).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}
