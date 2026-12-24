package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
)

const bootstrapLockKey = "olp:pricing-catalog-bootstrap"

// BootstrapCatalog seeds the bundled signed reference catalog as a system-attributed
// pricing source, snapshot, and Revision 1 in a single transaction when the
// installation has no pricing revisions and no reserved pricing currency.
//
// It is idempotent across restarts and multi-replica startups via a PostgreSQL
// transaction-scoped advisory lock and never overwrites existing revisions or currency.
func BootstrapCatalog(ctx context.Context, pool *pgxpool.Pool, signed *catalog.Signed, normalizer pricebook.Normalizer, log *slog.Logger) (bool, error) {
	if pool == nil || signed == nil || signed.Catalog == nil {
		return false, nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin pricing bootstrap: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	seeded, revision, err := bootstrapCatalogTx(ctx, tx, signed, normalizer, time.Now().UTC())
	if err != nil {
		return false, err
	}
	if !seeded {
		return false, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit pricing bootstrap: %w", err)
	}
	if log != nil {
		log.Info("seeded bundled reference catalog pricing",
			"revision", revision.Revision,
			"prices", len(revision.Prices),
			"currency", signed.Catalog.Currency,
			"catalog_published_at", signed.Catalog.PublishedAt,
			"catalog_key_id", signed.KeyID,
		)
	}
	return true, nil
}

func bootstrapCatalogTx(ctx context.Context, tx pgx.Tx, signed *catalog.Signed, normalizer pricebook.Normalizer, now time.Time) (bool, pricebook.Revision, error) {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", bootstrapLockKey); err != nil {
		return false, pricebook.Revision{}, fmt.Errorf("acquire pricing bootstrap lock: %w", err)
	}
	var initialized bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM olp.pricing_revisions)
		     OR EXISTS(SELECT 1 FROM olp.pricing_currency)`,
	).Scan(&initialized); err != nil {
		return false, pricebook.Revision{}, fmt.Errorf("check pricing bootstrap state: %w", err)
	}
	if initialized {
		return false, pricebook.Revision{}, nil
	}

	doc, _ := catalogDocument(signed.Catalog, normalizer)
	normalized, currency, err := pricebook.ValidatePrices(doc.Prices, normalizer)
	if err != nil {
		return false, pricebook.Revision{}, fmt.Errorf("validate bundled catalog prices: %w", err)
	}
	if currency != doc.Currency {
		return false, pricebook.Revision{}, errors.New("bundled catalog currency does not match its prices")
	}
	doc.Prices = normalized
	encoded := encodeSourceDocument(doc)
	digest := sha256.Sum256(encoded)
	sum := hex.EncodeToString(digest[:])

	defaultInterval := DefaultCatalogSyncIntervalSeconds
	nextSync := nextSyncTime(now, true, &defaultInterval)

	var sourceID string
	err = tx.QueryRow(ctx,
		"SELECT id::text FROM olp.pricing_sources WHERE name=$1 AND format=$2 AND url IS NULL",
		BundledCatalogSourceName, FormatCatalog,
	).Scan(&sourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		sourceID = ids.New()
		if _, err = tx.Exec(ctx,
			`INSERT INTO olp.pricing_sources
			 (id, name, format, url, enabled, etag, created_by, catalog_published_at,
			  sync_interval_seconds, auto_publish, last_sync_at, last_sync_status, last_sync_error, next_sync_at)
			 VALUES ($1, $2, $3, NULL, true, $4, NULL, $5, $6, true, $7, $8, NULL, $9)`,
			sourceID, BundledCatalogSourceName, FormatCatalog, ids.New(), signed.Catalog.PublishedAt,
			defaultInterval, now, SyncStatusPublished, nextSync,
		); err != nil {
			return false, pricebook.Revision{}, fmt.Errorf("create bundled catalog pricing source: %w", err)
		}
	} else if err != nil {
		return false, pricebook.Revision{}, fmt.Errorf("lookup bundled catalog pricing source: %w", err)
	} else {
		if _, err = tx.Exec(ctx,
			`UPDATE olp.pricing_sources
			 SET catalog_published_at=$2, last_sync_at=$3, last_sync_status=$4, last_sync_error=NULL, next_sync_at=$5
			 WHERE id=$1`,
			sourceID, signed.Catalog.PublishedAt, now, SyncStatusPublished, nextSync,
		); err != nil {
			return false, pricebook.Revision{}, fmt.Errorf("update bundled catalog pricing source: %w", err)
		}
	}

	var snapshotID string
	if err = tx.QueryRow(ctx,
		`INSERT INTO olp.pricing_source_snapshots
		 (id, source_id, sha256, document, catalog_sha256, catalog_published_at, catalog_key_id)
		 VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7)
		 ON CONFLICT (source_id, sha256) DO UPDATE SET source_id = EXCLUDED.source_id
		 RETURNING id::text`,
		ids.New(), sourceID, sum, string(encoded), signed.SHA256, signed.Catalog.PublishedAt, signed.KeyID,
	).Scan(&snapshotID); err != nil {
		return false, pricebook.Revision{}, fmt.Errorf("store bundled catalog snapshot: %w", err)
	}

	revision, err := pricebook.CreateRevision(ctx, tx, "", now, normalized, normalizer)
	if err != nil {
		return false, pricebook.Revision{}, fmt.Errorf("publish bundled catalog revision: %w", err)
	}
	if _, err = tx.Exec(ctx,
		"UPDATE olp.pricing_revisions SET source_snapshot_id=$1 WHERE id=$2",
		snapshotID, revision.ID,
	); err != nil {
		return false, pricebook.Revision{}, fmt.Errorf("link bundled catalog snapshot to revision: %w", err)
	}
	revision.SourceSnapshotID = &snapshotID
	name := BundledCatalogSourceName
	revision.SourceName = &name
	return true, revision, nil
}
