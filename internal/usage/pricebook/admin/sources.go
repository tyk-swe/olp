package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

const (
	FormatPrices  = "prices"
	FormatCatalog = "catalog"

	BundledCatalogSourceName = "Bundled reference catalog"

	MinSyncIntervalSeconds            = 60
	MaxSyncIntervalSeconds            = 2592000
	DefaultCatalogSyncIntervalSeconds = 86400

	SyncStatusOK        = "ok"
	SyncStatusUnchanged = "unchanged"
	SyncStatusPublished = "published"
	SyncStatusError     = "error"
)

type Source struct {
	ID                  string     `json:"id"`
	Name                string     `json:"name"`
	Format              string     `json:"format"`
	URL                 *string    `json:"url"`
	Enabled             bool       `json:"enabled"`
	ETag                string     `json:"etag"`
	CreatedBy           *string    `json:"created_by"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	SyncIntervalSeconds *int       `json:"sync_interval_seconds"`
	AutoPublish         bool       `json:"auto_publish"`
	LastSyncAt          *time.Time `json:"last_sync_at"`
	LastSyncStatus      *string    `json:"last_sync_status"`
	LastSyncError       *string    `json:"last_sync_error"`
	NextSyncAt          *time.Time `json:"next_sync_at"`
}

type SourceSnapshot struct {
	ID         string           `json:"id"`
	SourceID   string           `json:"source_id"`
	SHA256     string           `json:"sha256"`
	Currency   string           `json:"currency"`
	PriceCount int              `json:"price_count"`
	FetchedAt  time.Time        `json:"fetched_at"`
	Document   json.RawMessage  `json:"document,omitempty"`
	Catalog    *SnapshotCatalog `json:"catalog"`
}

type SourceDiff struct {
	Added        []map[string]string `json:"added"`
	Removed      []map[string]string `json:"removed"`
	Changed      []map[string]string `json:"changed"`
	AddedCount   int                 `json:"added_count"`
	RemovedCount int                 `json:"removed_count"`
	ChangedCount int                 `json:"changed_count"`
}

type SourceRefresh struct {
	Source   Source         `json:"source"`
	Snapshot SourceSnapshot `json:"snapshot"`
	Diff     SourceDiff     `json:"diff"`
	Skipped  []SkippedPrice `json:"skipped"`
}

const sourceFetchTimeout = 15 * time.Second

const maxSourceDocumentBytes = 4 << 20

type sourceDocument struct {
	Currency        string                 `json:"currency"`
	EffectiveAt     *time.Time             `json:"effective_at"`
	Prices          []rates.Price          `json:"prices"`
	Unrepresentable []UnrepresentablePrice `json:"unrepresentable,omitempty"`
}

const sourceReturning = `id::text, name, format, url, enabled, etag::text, created_by::text,
        created_at, updated_at, sync_interval_seconds, auto_publish,
        last_sync_at, last_sync_status, last_sync_error, next_sync_at`

const sourceColumns = `SELECT ` + sourceReturning + ` FROM olp.pricing_sources`

const snapshotMetaReturning = `id::text, source_id::text, sha256, currency, price_count, fetched_at,
        catalog_sha256, catalog_published_at, catalog_key_id`

const snapshotMetaColumns = `SELECT ` + snapshotMetaReturning + ` FROM olp.pricing_source_snapshots`

const snapshotReturning = `id::text, source_id::text, sha256, currency, price_count, document, fetched_at,
        catalog_sha256, catalog_published_at, catalog_key_id`

const snapshotColumns = `SELECT ` + snapshotReturning + ` FROM olp.pricing_source_snapshots`

func scanSource(row pgx.Row) (Source, error) {
	var source Source
	err := row.Scan(&source.ID, &source.Name, &source.Format, &source.URL, &source.Enabled,
		&source.ETag, &source.CreatedBy, &source.CreatedAt, &source.UpdatedAt,
		&source.SyncIntervalSeconds, &source.AutoPublish,
		&source.LastSyncAt, &source.LastSyncStatus, &source.LastSyncError, &source.NextSyncAt)
	source.CreatedAt = source.CreatedAt.UTC()
	source.UpdatedAt = source.UpdatedAt.UTC()
	if source.LastSyncAt != nil {
		t := source.LastSyncAt.UTC()
		source.LastSyncAt = &t
	}
	if source.NextSyncAt != nil {
		t := source.NextSyncAt.UTC()
		source.NextSyncAt = &t
	}
	return source, err
}

func populateSnapshotMetadata(snapshot *SourceSnapshot, catalogSHA256, catalogKeyID *string, catalogPublishedAt *time.Time) {
	if catalogSHA256 != nil && catalogPublishedAt != nil && catalogKeyID != nil {
		snapshot.Catalog = &SnapshotCatalog{SHA256: *catalogSHA256, PublishedAt: catalogPublishedAt.UTC().Format(time.RFC3339), KeyID: *catalogKeyID}
	}
	snapshot.FetchedAt = snapshot.FetchedAt.UTC()
}

func scanSnapshotMeta(row pgx.Row) (SourceSnapshot, error) {
	var snapshot SourceSnapshot
	var catalogSHA256, catalogKeyID *string
	var catalogPublishedAt *time.Time
	err := row.Scan(&snapshot.ID, &snapshot.SourceID, &snapshot.SHA256,
		&snapshot.Currency, &snapshot.PriceCount, &snapshot.FetchedAt,
		&catalogSHA256, &catalogPublishedAt, &catalogKeyID)
	if err != nil {
		return snapshot, err
	}
	populateSnapshotMetadata(&snapshot, catalogSHA256, catalogKeyID, catalogPublishedAt)
	return snapshot, nil
}

func scanSnapshot(row pgx.Row) (SourceSnapshot, error) {
	var snapshot SourceSnapshot
	var document []byte
	var catalogSHA256, catalogKeyID *string
	var catalogPublishedAt *time.Time
	err := row.Scan(&snapshot.ID, &snapshot.SourceID, &snapshot.SHA256,
		&snapshot.Currency, &snapshot.PriceCount, &document, &snapshot.FetchedAt,
		&catalogSHA256, &catalogPublishedAt, &catalogKeyID)
	if err != nil {
		return snapshot, err
	}
	populateSnapshotMetadata(&snapshot, catalogSHA256, catalogKeyID, catalogPublishedAt)
	snapshot.Document = json.RawMessage(document)
	return snapshot, nil
}

func loadSource(ctx context.Context, q database.Queryer, id string) (Source, error) {
	return scanSource(q.QueryRow(ctx, sourceColumns+" WHERE id=$1", id))
}

type sourceInput struct {
	Name                string                 `json:"name"`
	Format              string                 `json:"format"`
	URL                 *string                `json:"url"`
	Enabled             *bool                  `json:"enabled"`
	SyncIntervalSeconds nullable.Nullable[int] `json:"sync_interval_seconds"`
	AutoPublish         *bool                  `json:"auto_publish"`
}

func validateSyncInterval(seconds *int) error {
	if seconds == nil {
		return nil
	}
	if *seconds < MinSyncIntervalSeconds || *seconds > MaxSyncIntervalSeconds {
		return problem.Invalid("sync_interval_seconds",
			"Choose a sync interval between 60 seconds and 30 days, or null to disable scheduled sync.")
	}
	return nil
}

func nextSyncTime(now time.Time, enabled bool, intervalSeconds *int) *time.Time {
	if !enabled || intervalSeconds == nil {
		return nil
	}
	t := now.UTC().Add(time.Duration(*intervalSeconds) * time.Second)
	return &t
}

type fetchedSource struct {
	Document sourceDocument
	Encoded  []byte
	Catalog  *catalog.Signed
	Skipped  []SkippedPrice
}

func signatureURL(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Path == "" {
		return "", errors.New("the catalog URL has no path")
	}
	escapedPath := u.EscapedPath() + ".sig"
	u.Path += ".sig"
	u.RawPath = escapedPath
	return u.String(), nil
}

func encodeSourceDocument(doc sourceDocument) []byte {
	prices := slices.Clone(doc.Prices)
	slices.SortFunc(prices, func(a, b rates.Price) int {
		return strings.Compare(pricebook.DimensionKey(a), pricebook.DimensionKey(b))
	})
	sorted := sourceDocument{Currency: doc.Currency, EffectiveAt: doc.EffectiveAt, Prices: prices, Unrepresentable: doc.Unrepresentable}
	data, err := json.Marshal(sorted)
	if err != nil {
		return nil
	}
	return data
}

// advanceCatalog records the newest catalog a source took, refusing an older
// one: a replayed signed catalog must never roll the source's prices back.
func advanceCatalog(ctx context.Context, tx pgx.Tx, sourceID string, published time.Time) error {
	var newest *time.Time
	if err := tx.QueryRow(ctx, "SELECT catalog_published_at FROM olp.pricing_sources WHERE id=$1 FOR UPDATE", sourceID).Scan(&newest); err != nil {
		return err
	}
	if newest != nil && published.Before(*newest) {
		return problem.Fail(http.StatusUnprocessableEntity, "catalog_outdated", "The catalog is older than one this source already took.")
	}
	_, err := tx.Exec(ctx, "UPDATE olp.pricing_sources SET catalog_published_at=$2 WHERE id=$1", sourceID, published)
	return err
}

func dimensionSortKey(dimensions map[string]string) string {
	parts := make([]string, 0, len(dimensions))
	for _, key := range []string{"provider_kind", "provider_id", "vendor_id", "model", "operation"} {
		parts = append(parts, dimensions[key])
	}
	return strings.Join(parts, "\x00")
}

type publishInput struct {
	EffectiveAt *time.Time    `json:"effective_at"`
	Overrides   []rates.Price `json:"overrides"`
}
