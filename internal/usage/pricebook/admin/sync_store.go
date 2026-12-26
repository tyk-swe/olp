package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/catalog"
)

// A snapshot is immutable: refetching identical prices keeps the first
// snapshot and the catalog provenance it was taken from.
const upsertSnapshotSQL = `INSERT INTO olp.pricing_source_snapshots
	(id, source_id, sha256, currency, price_count, document, catalog_sha256, catalog_published_at, catalog_key_id)
	VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9)
	ON CONFLICT (source_id, sha256) DO UPDATE SET source_id = EXCLUDED.source_id
	RETURNING `

const updateSyncStatusSQL = `UPDATE olp.pricing_sources
	SET last_sync_at=$2, last_sync_status=$3, last_sync_error=$4, next_sync_at=$5,
	    catalog_published_at=COALESCE($6, catalog_published_at)
	WHERE id=$1`

type syncStatusUpdate struct {
	SourceID           string
	ExpectedETag       *string
	SyncedAt           time.Time
	Status             string
	Error              *string
	NextSyncAt         *time.Time
	CatalogPublishedAt *time.Time
}

// Match the management write scope before checking the installation currency
// or allocating the next revision. Per-source locks cannot serialize either.
func lockPricingRevisions(ctx context.Context, tx pgx.Tx) error {
	return database.Acquire(ctx, tx, database.Root("pricing_revisions", "", database.Exclusive))
}

func hashSourceDocument(encoded []byte) string {
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func snapshotCatalogColumns(signed *catalog.Signed) (sha256Sum, keyID *string, publishedAt *time.Time) {
	if signed == nil {
		return nil, nil, nil
	}
	return &signed.SHA256, &signed.KeyID, &signed.Catalog.PublishedAt
}

func lookupSourceSnapshot(ctx context.Context, q database.Queryer, sourceID, sum string) (snapshotID string, existed, stillCurrent bool, err error) {
	err = q.QueryRow(ctx,
		`SELECT s.id::text, COALESCE((
            SELECT r.source_snapshot_id = s.id
            FROM olp.pricing_revisions r
            JOIN olp.pricing_source_snapshots prior ON prior.id = r.source_snapshot_id
            WHERE prior.source_id = s.source_id
            ORDER BY r.revision DESC LIMIT 1
        ), false) FROM olp.pricing_source_snapshots s WHERE source_id=$1 AND sha256=$2`,
		sourceID, sum,
	).Scan(&snapshotID, &stillCurrent)
	if err == nil {
		return snapshotID, true, stillCurrent, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	return "", false, false, err
}

func upsertSourceSnapshotID(ctx context.Context, q database.Queryer, sourceID, sum string, doc sourceDocument, encoded []byte, signed *catalog.Signed) (string, error) {
	catalogSHA256, catalogKeyID, catalogPublishedAt := snapshotCatalogColumns(signed)
	var snapshotID string
	err := q.QueryRow(ctx,
		upsertSnapshotSQL+"id::text",
		ids.New(), sourceID, sum, doc.Currency, len(doc.Prices), string(encoded), catalogSHA256, catalogPublishedAt, catalogKeyID,
	).Scan(&snapshotID)
	return snapshotID, err
}

func upsertSourceSnapshot(ctx context.Context, q database.Queryer, sourceID, sum string, doc sourceDocument, encoded []byte, signed *catalog.Signed) (SourceSnapshot, error) {
	catalogSHA256, catalogKeyID, catalogPublishedAt := snapshotCatalogColumns(signed)
	return scanSnapshot(q.QueryRow(ctx,
		upsertSnapshotSQL+snapshotReturning,
		ids.New(), sourceID, sum, doc.Currency, len(doc.Prices), string(encoded), catalogSHA256, catalogPublishedAt, catalogKeyID,
	))
}

func linkRevisionSnapshot(ctx context.Context, exec database.Execer, snapshotID, revisionID string) error {
	_, err := exec.Exec(ctx,
		"UPDATE olp.pricing_revisions SET source_snapshot_id=$1 WHERE id=$2",
		snapshotID, revisionID,
	)
	return err
}

func updateSourceSyncStatus(ctx context.Context, exec database.Execer, u syncStatusUpdate) error {
	// Failures can be recorded outside the publication transaction. Never
	// overwrite a newer source configuration or refresh in that case.
	_, err := exec.Exec(ctx, updateSyncStatusSQL+`
		AND ($7::uuid IS NULL OR (etag=$7 AND (next_sync_at IS NULL OR next_sync_at<=$2)))`,
		u.SourceID, u.SyncedAt, u.Status, u.Error, u.NextSyncAt, u.CatalogPublishedAt, u.ExpectedETag,
	)
	return err
}

func updateSourceSyncStatusReturning(ctx context.Context, q database.Queryer, u syncStatusUpdate) (Source, error) {
	return scanSource(q.QueryRow(ctx, updateSyncStatusSQL+" RETURNING "+sourceReturning,
		u.SourceID, u.SyncedAt, u.Status, u.Error, u.NextSyncAt, u.CatalogPublishedAt,
	))
}
