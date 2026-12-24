package resources

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/platform/database"
)

func (s *RetainedStore) prepareRetainedMutation(ctx context.Context, r *Resource, operation, key string, digest []byte, paid bool) error {
	if r == nil || len(key) < 1 || len(key) > 128 || len(digest) != 32 {
		return ErrSubmissionConflict
	}
	version, err := database.WithTxValue(ctx, s.pool, func(tx pgx.Tx) (int64, error) {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, r.APIKeyID+":"+operation+":"+key); err != nil {
			return 0, err
		}
		var settlementState string
		err := tx.QueryRow(ctx, `SELECT state FROM olp.retained_settlements WHERE resource_id=$1 FOR UPDATE`, r.UUID).Scan(&settlementState)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		if paid && settlementState == "closed" {
			return 0, ErrSubmissionConflict
		}
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.retained_mutations WHERE api_key_id=$1 AND operation=$2 AND submission_key=$3)`, r.APIKeyID, operation, key).Scan(&exists); err != nil {
			return 0, err
		}
		if exists {
			return 0, ErrSubmissionConflict
		}
		nextVersion := r.MutationVersion
		if paid {
			err = tx.QueryRow(ctx, `UPDATE olp.provider_resources SET mutation_version=mutation_version+1 WHERE id=$1 AND api_key_id=$2 AND state<>'deleted' RETURNING mutation_version`, r.UUID, r.APIKeyID).Scan(&nextVersion)
			if errors.Is(err, pgx.ErrNoRows) {
				return 0, ErrSubmissionConflict
			}
			if err != nil {
				return 0, err
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO olp.retained_mutations(api_key_id,operation,submission_key,resource_id,request_digest,state) VALUES($1,$2,$3,$4,$5,'dispatched')`, r.APIKeyID, operation, key, r.UUID, digest); err != nil {
			return 0, err
		}
		return nextVersion, nil
	})
	if err != nil {
		return err
	}
	r.MutationVersion = version
	return nil
}

func (s *RetainedStore) unknownRetainedMutation(ctx context.Context, id uuid.UUID, key, operation string) error {
	_, err := s.pool.Exec(ctx, `UPDATE olp.retained_mutations SET state='submission_unknown',updated_at=now() WHERE resource_id=$1 AND submission_key=$2 AND operation=$3 AND state='dispatched'`, id, key, operation)
	return err
}

func (s *RetainedStore) acceptRetainedMutation(ctx context.Context, id uuid.UUID, key, operation string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE olp.retained_mutations SET state='accepted',updated_at=now() WHERE resource_id=$1 AND submission_key=$2 AND operation=$3 AND state='dispatched'`, id, key, operation)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrSubmissionConflict
	}
	return nil
}

func (s *RetainedStore) SaveRetainedResult(ctx context.Context, r *Resource) error {
	return s.saveRetainedResult(ctx, r, false)
}

// SaveRetainedResults pipelines non-mutation retained resource metadata updates
// in a single PostgreSQL batch round trip.
func (s *RetainedStore) SaveRetainedResults(ctx context.Context, items []*Resource) error {
	if len(items) == 0 {
		return nil
	}
	if len(items) == 1 {
		return s.SaveRetainedResult(ctx, items[0])
	}
	for _, r := range items {
		if r == nil || len(r.Metadata) > metadataLimit {
			return ErrContract
		}
	}
	var batch pgx.Batch
	for _, r := range items {
		batch.Queue(
			`UPDATE olp.provider_resources SET metadata=metadata||$2::jsonb,expires_at=$3,state=$5,updated_at=clock_timestamp() WHERE id=$1 AND mutation_version=$6 AND ($7 OR updated_at=$4) AND state<>'deleted' RETURNING updated_at`,
			r.UUID, r.Metadata, r.ExpiresAt, r.UpdatedAt, r.State, r.MutationVersion, false,
		)
	}
	br := s.pool.SendBatch(ctx, &batch)
	defer func() { _ = br.Close() }()
	for _, r := range items {
		var updated time.Time
		err := br.QueryRow().Scan(&updated)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSubmissionConflict
		}
		if err != nil {
			return err
		}
		r.UpdatedAt = updated
	}
	return br.Close()
}

func (s *RetainedStore) SaveRetainedMutationResult(ctx context.Context, r *Resource) error {
	if r == nil || r.MutationVersion == 0 {
		return ErrContract
	}
	return s.saveRetainedResult(ctx, r, true)
}

func (s *RetainedStore) saveRetainedResult(ctx context.Context, r *Resource, mutation bool) error {
	if r == nil || len(r.Metadata) > metadataLimit {
		return ErrContract
	}
	var updated time.Time
	err := s.pool.QueryRow(ctx, `UPDATE olp.provider_resources SET metadata=metadata||$2::jsonb,expires_at=$3,state=$5,updated_at=clock_timestamp() WHERE id=$1 AND mutation_version=$6 AND ($7 OR updated_at=$4) AND state<>'deleted' RETURNING updated_at`, r.UUID, r.Metadata, r.ExpiresAt, r.UpdatedAt, r.State, r.MutationVersion, mutation).Scan(&updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSubmissionConflict
	}
	if err != nil {
		return err
	}
	r.UpdatedAt = updated
	return nil
}

func (s *RetainedStore) rejectRetained(ctx context.Context, r *Resource, key, operation string, create bool) error {
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if !create {
			tag, err := tx.Exec(ctx, `UPDATE olp.retained_mutations SET state='not_accepted',updated_at=clock_timestamp() WHERE resource_id=$1 AND submission_key=$2 AND operation=$3 AND state='dispatched'`, r.UUID, key, operation)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return ErrSubmissionConflict
			}
			return nil
		}
		tag, err := tx.Exec(ctx, `UPDATE olp.retained_submissions SET state='not_accepted',updated_at=now() WHERE resource_id=$1 AND state='dispatched'`, r.UUID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrSubmissionConflict
		}
		if _, err = tx.Exec(ctx, `UPDATE olp.provider_resources SET state='not_accepted',updated_at=clock_timestamp() WHERE id=$1`, r.UUID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE olp.retained_settlements SET state='closed',updated_at=clock_timestamp() WHERE resource_id=$1`, r.UUID)
		return err
	})
}
