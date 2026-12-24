package admin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func (s *API) listPricingSources(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var err error
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := s.Access.Pool.Query(r.Context(),
		sourceColumns+" WHERE id<$1::uuid ORDER BY id DESC LIMIT $2", page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Source, error) { return scanSource(row) })
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(source Source) string { return source.ID }), nil
}

func (s *API) getPricingSource(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var err error
	id, err := httpkit.IDParam(r, "pricing_source_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	source, err := loadSource(r.Context(), s.Access.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(source, source.ETag), nil
}

func (s *API) createPricingSource(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input sourceInput
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(s.Access, r, access.Create("pricing_sources", nil, strings.TrimSpace(input.Name)), input, access.Unlocked, func(tx pgx.Tx, principal authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		if err := s.validateSourceInput(&input); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		enabled := true
		if input.Enabled != nil {
			enabled = *input.Enabled
		}
		autoPublish := false
		if input.AutoPublish != nil {
			autoPublish = *input.AutoPublish
		}
		var syncInterval *int
		if input.SyncIntervalSeconds.Set {
			syncInterval = input.SyncIntervalSeconds.Value
		} else if input.Format == FormatCatalog && input.URL != nil {
			defaultInterval := DefaultCatalogSyncIntervalSeconds
			syncInterval = &defaultInterval
		}
		nextSync := nextSyncTime(time.Now().UTC(), enabled, syncInterval)
		id, etag := ids.New(), ids.New()
		source, err := scanSource(tx.QueryRow(r.Context(),
			`INSERT INTO olp.pricing_sources
			 (id, name, format, url, enabled, etag, created_by, sync_interval_seconds, auto_publish, next_sync_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			 RETURNING `+sourceReturning,
			id, strings.TrimSpace(input.Name), input.Format, input.URL, enabled, etag, principal.UserID(),
			syncInterval, autoPublish, nextSync))
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result := httpkit.Reply{Status: 201, ETag: source.ETag,
			Location: "/api/v1/pricing/sources/" + source.ID, Body: source}
		return result, access.Event{Action: "pricing_source.create", Resource: "pricing_source", ID: source.ID}, nil
	})
}

func (s *API) validateSourceInput(input *sourceInput) error {
	if err := problem.ValidateText("name", input.Name, 100); err != nil {
		return err
	}
	if input.Format == "" {
		input.Format = FormatPrices
	}
	if input.Format != FormatPrices && input.Format != FormatCatalog {
		return problem.Invalid("format", "Use prices or catalog.")
	}
	if err := validateSyncInterval(input.SyncIntervalSeconds.Value); err != nil {
		return err
	}
	if input.URL == nil {
		if input.Format == FormatPrices {
			return problem.Invalid("url", "A price list source needs a URL.")
		}
		return nil
	}
	trimmed := strings.TrimSpace(*input.URL)
	input.URL = &trimmed
	return s.validateSourceURL(trimmed)
}

func (s *API) validateSourceURL(raw string) error {
	if s.Egress == nil {
		return problem.Fail(503, "egress_policy_unavailable", "Source fetching is not configured on this installation.")
	}
	if _, err := s.Egress.ValidateEndpoint(raw); err != nil {
		return problem.Fail(422, "invalid_url", "The source URL is not permitted by egress policy.")
	}
	return nil
}

func sourceUpdatePlan(id string, raw json.RawMessage) (access.WritePlan, string, error) {
	plan := access.Row("pricing_sources", id)
	var name *string
	if raw != nil && json.Unmarshal(raw, &name) != nil {
		return access.WritePlan{}, "", problem.Invalid("name", "Use a non-empty source name.")
	}
	if name == nil {
		return plan, "", nil
	}
	if err := problem.ValidateText("name", *name, 100); err != nil {
		return access.WritePlan{}, "", err
	}
	trimmed := strings.TrimSpace(*name)
	return plan.And(access.Create("pricing_sources", nil, trimmed)), trimmed, nil
}

func (s *API) updatePricingSource(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var patch map[string]json.RawMessage
	if err := httpkit.Decode(r, &patch); err != nil {
		return httpkit.Reply{}, err
	}
	if len(patch) == 0 {
		return httpkit.Reply{}, problem.Invalid("source", "Send at least one field to update.")
	}
	for field := range patch {
		if field == "format" {
			return httpkit.Reply{}, problem.Invalid(field, "A source keeps its format; create another source instead.")
		}
		if field != "name" && field != "url" && field != "enabled" && field != "sync_interval_seconds" && field != "auto_publish" {
			return httpkit.Reply{}, problem.Invalid(field, "Unknown pricing source field.")
		}
	}
	id, err := httpkit.IDParam(r, "pricing_source_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	plan, nextName, err := sourceUpdatePlan(id, patch["name"])
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(s.Access, r, plan, func(tx pgx.Tx, _ authz.Principal) (Source, error) {
		return loadSource(r.Context(), tx, id)
	}, func(tx pgx.Tx, _ authz.Principal, source Source) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, source.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		name, rawURL, enabled := cmp.Or(nextName, source.Name), source.URL, source.Enabled
		syncInterval, autoPublish := source.SyncIntervalSeconds, source.AutoPublish
		scheduleChanged := false
		if raw, ok := patch["url"]; ok {
			if err := json.Unmarshal(raw, &rawURL); err != nil {
				return httpkit.Reply{}, access.Event{}, problem.Invalid("url", "Use a valid source URL.")
			}
			if rawURL == nil {
				if source.Format == FormatPrices {
					return httpkit.Reply{}, access.Event{}, problem.Invalid("url", "A price list source needs a URL.")
				}
			} else {
				trimmed := strings.TrimSpace(*rawURL)
				if err := s.validateSourceURL(trimmed); err != nil {
					return httpkit.Reply{}, access.Event{}, err
				}
				rawURL = &trimmed
			}
		}
		if raw, ok := patch["enabled"]; ok {
			if err := json.Unmarshal(raw, &enabled); err != nil {
				return httpkit.Reply{}, access.Event{}, problem.Invalid("enabled", "Use true or false.")
			}
			if enabled != source.Enabled {
				scheduleChanged = true
			}
		}
		if raw, ok := patch["sync_interval_seconds"]; ok {
			var parsed optionalInt
			if err := json.Unmarshal(raw, &parsed); err != nil {
				return httpkit.Reply{}, access.Event{}, problem.Invalid("sync_interval_seconds", "Use an integer number of seconds or null.")
			}
			if err := validateSyncInterval(parsed.Value); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			syncInterval = parsed.Value
			scheduleChanged = true
		}
		if raw, ok := patch["auto_publish"]; ok {
			if err := json.Unmarshal(raw, &autoPublish); err != nil {
				return httpkit.Reply{}, access.Event{}, problem.Invalid("auto_publish", "Use true or false.")
			}
		}
		nextSync := source.NextSyncAt
		if scheduleChanged {
			nextSync = nextSyncTime(time.Now().UTC(), enabled, syncInterval)
		}
		updated, err := scanSource(tx.QueryRow(r.Context(),
			`UPDATE olp.pricing_sources
			 SET name=$2, url=$3, enabled=$4, sync_interval_seconds=$5, auto_publish=$6, next_sync_at=$7, etag=$8, updated_at=now()
			 WHERE id=$1
			 RETURNING `+sourceReturning,
			id, name, rawURL, enabled, syncInterval, autoPublish, nextSync, ids.New()))
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(updated, updated.ETag), access.Event{Action: "pricing_source.update", Resource: "pricing_source", ID: updated.ID}, nil
	})
}

func (s *API) refreshPricingSource(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "pricing_source_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.Row("pricing_sources", id)
	load := func(tx pgx.Tx, _ authz.Principal) (Source, error) {
		return loadSource(r.Context(), tx, id)
	}
	source, err := access.Prepare(s.Access, r, plan, load)
	if err != nil {
		return httpkit.Reply{}, err
	}
	fetched, err := s.fetchSource(r.Context(), source)
	if err != nil {
		return httpkit.Reply{}, err
	}
	digest := sha256.Sum256(fetched.Encoded)
	sum := hex.EncodeToString(digest[:])
	diff, err := s.diffLatest(r.Context(), fetched.Document.Prices)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(s.Access, r, plan, load, func(tx pgx.Tx, _ authz.Principal, current Source) (httpkit.Reply, access.Event, error) {
		if current.ETag != source.ETag {
			return httpkit.Reply{}, access.Event{}, problem.Fail(412, "etag_mismatch", "The pricing source changed during refresh. Reload and retry.")
		}
		var catalogSHA256, catalogKeyID *string
		var catalogPublishedAt *time.Time
		if signed := fetched.Catalog; signed != nil {
			if err := advanceCatalog(r.Context(), tx, source.ID, signed.Catalog.PublishedAt); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			catalogSHA256, catalogKeyID, catalogPublishedAt = &signed.SHA256, &signed.KeyID, &signed.Catalog.PublishedAt
		}
		// A snapshot is immutable: refetching identical prices keeps the first
		// snapshot and the catalog provenance it was taken from.
		snapshot, err := scanSnapshot(tx.QueryRow(r.Context(),
			`INSERT INTO olp.pricing_source_snapshots (id, source_id, sha256, document, catalog_sha256, catalog_published_at, catalog_key_id)
			 VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7)
			 ON CONFLICT (source_id, sha256) DO UPDATE SET source_id = EXCLUDED.source_id
			 RETURNING `+snapshotReturning,
			ids.New(), source.ID, sum, string(fetched.Encoded), catalogSHA256, catalogPublishedAt, catalogKeyID))
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		now := time.Now().UTC()
		status := SyncStatusOK
		if diff.AddedCount == 0 && diff.RemovedCount == 0 && diff.ChangedCount == 0 {
			status = SyncStatusUnchanged
		}
		updatedSource, err := scanSource(tx.QueryRow(r.Context(),
			`UPDATE olp.pricing_sources
			 SET last_sync_at=$2, last_sync_status=$3, last_sync_error=NULL, next_sync_at=$4
			 WHERE id=$1
			 RETURNING `+sourceReturning,
			source.ID, now, status, nextSyncTime(now, current.Enabled, current.SyncIntervalSeconds)))
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		refresh := SourceRefresh{Source: updatedSource, Snapshot: snapshot, Diff: diff, Skipped: fetched.Skipped}
		return httpkit.OK(refresh), access.Event{Action: "pricing_source.refresh", Resource: "pricing_source", ID: source.ID}, nil
	})
}

func (s *API) diffLatest(ctx context.Context, candidate []rates.Price) (SourceDiff, error) {
	return diffLatestPrices(ctx, s.Access.Pool, candidate)
}

func diffLatestPrices(ctx context.Context, q database.Queryer, candidate []rates.Price) (SourceDiff, error) {
	revisions, _, err := pricebook.ListRevisions(ctx, q, nil, 1)
	if err != nil {
		return SourceDiff{}, err
	}
	current := map[string]rates.Price{}
	if len(revisions) > 0 {
		for _, price := range revisions[0].Prices {
			current[pricebook.DimensionKey(price)] = price
		}
	}
	incoming := map[string]rates.Price{}
	for _, price := range candidate {
		incoming[pricebook.DimensionKey(price)] = price
	}
	diff := SourceDiff{Added: []map[string]string{}, Removed: []map[string]string{}, Changed: []map[string]string{}}
	for key, price := range incoming {
		existing, ok := current[key]
		switch {
		case !ok:
			diff.Added = append(diff.Added, pricebook.PriceDimensions(price))
		case !pricebook.SamePrice(existing, price):
			diff.Changed = append(diff.Changed, pricebook.PriceDimensions(price))
		}
	}
	for key, price := range current {
		if _, ok := incoming[key]; !ok {
			diff.Removed = append(diff.Removed, pricebook.PriceDimensions(price))
		}
	}
	sortDimensions := func(list []map[string]string) {
		slices.SortFunc(list, func(a, b map[string]string) int {
			return strings.Compare(dimensionSortKey(a), dimensionSortKey(b))
		})
	}
	sortDimensions(diff.Added)
	sortDimensions(diff.Removed)
	sortDimensions(diff.Changed)
	diff.AddedCount, diff.RemovedCount, diff.ChangedCount = len(diff.Added), len(diff.Removed), len(diff.Changed)
	return diff, nil
}

func (s *API) listPricingSourceSnapshots(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var err error
	id, err := httpkit.IDParam(r, "pricing_source_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if _, err = loadSource(r.Context(), s.Access.Pool, id); err != nil {
		return httpkit.Reply{}, err
	}
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := s.Access.Pool.Query(r.Context(),
		snapshotColumns+" WHERE source_id=$1 AND id<$2::uuid ORDER BY id DESC LIMIT $3",
		id, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SourceSnapshot, error) { return scanSnapshot(row) })
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(snapshot SourceSnapshot) string { return snapshot.ID }), nil
}

func (s *API) publishPricingSourceSnapshot(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input publishInput
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	id, err := httpkit.IDParam(r, "pricing_source_snapshot_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(s.Access, r, access.Row("pricing_source_snapshots", id).And(access.Change("pricing_revisions", "")), input, access.Unlocked, func(tx pgx.Tx, principal authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		snapshot, err := scanSnapshot(tx.QueryRow(r.Context(), snapshotColumns+" WHERE id=$1", id))
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var doc sourceDocument
		if err = json.Unmarshal(snapshot.Document, &doc); err != nil {
			return httpkit.Reply{}, access.Event{}, errors.New("stored pricing source snapshot is invalid")
		}
		merged, err := pricebook.MergeSourceOverrides(doc.Prices, input.Overrides, s.Normalizer)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		_, currency, err := pricebook.ValidatePrices(merged, s.Normalizer)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if currency != doc.Currency {
			return httpkit.Reply{}, access.Event{}, problem.Fail(422, "invalid_price_set",
				"The merged price set must keep the source currency.")
		}
		effectiveAt := time.Now()
		if input.EffectiveAt != nil {
			effectiveAt = input.EffectiveAt.UTC()
			if effectiveAt.Before(time.Now()) {
				return httpkit.Reply{}, access.Event{}, problem.Invalid("effective_at",
					"Choose an effective time now or in the future.")
			}
		}
		revision, err := pricebook.CreateRevision(r.Context(), tx, principal.UserID(), effectiveAt, merged, s.Normalizer)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = tx.Exec(r.Context(),
			"UPDATE olp.pricing_revisions SET source_snapshot_id=$1 WHERE id=$2",
			snapshot.ID, revision.ID); err != nil {
			return httpkit.Reply{}, access.Event{}, fmt.Errorf("record pricing provenance: %w", err)
		}
		revision.SourceSnapshotID = &snapshot.ID
		result := httpkit.Reply{Status: 201, Body: revision}
		return result, access.Event{Action: "pricing_source.publish", Resource: "pricing_source_snapshot", ID: snapshot.ID}, nil
	})
}
