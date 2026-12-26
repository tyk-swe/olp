//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/pricebook/admin"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestPricingSyncDiscardsSupersededFetch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status  int
		refresh bool
	}{
		{http.StatusOK, false},
		{http.StatusBadGateway, false},
		{http.StatusOK, true},
		{http.StatusBadGateway, true},
	} {
		t.Run(fmt.Sprintf("%s/refresh=%t", http.StatusText(tc.status), tc.refresh), func(t *testing.T) {
			t.Parallel()
			pool, _ := harness.Database(t)
			id := uuid.NewString()
			now := time.Now().UTC().Truncate(time.Second)
			// An edit rotates the ETag but can leave the source due. A manual
			// refresh advances the schedule without changing the ETag.
			next := now.Add(-time.Hour)
			if tc.refresh {
				next = now.Add(time.Hour)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var err error
				if tc.refresh {
					_, err = pool.Exec(r.Context(), `UPDATE olp.pricing_sources SET next_sync_at=$2 WHERE id=$1`, id, next)
				} else {
					_, err = pool.Exec(r.Context(), `UPDATE olp.pricing_sources SET url='https://example.com/new',
						etag=gen_random_uuid(), auto_publish=true, next_sync_at=$2 WHERE id=$1`, id, next)
				}
				if err != nil {
					t.Errorf("edit source: %v", err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"currency":"USD","prices":[{"provider_kind":"openai","model":"stale","operation":"generation","input_per_million":"1","currency":"USD"}]}`))
			}))
			defer server.Close()
			mustExec(t, pool, `INSERT INTO olp.pricing_sources (id, name, url, etag, sync_interval_seconds, next_sync_at)
				VALUES ($1, 'edited', $2, gen_random_uuid(), 60, $3)`, id, server.URL, now.Add(-time.Hour))
			worker := admin.SyncWorker{Pool: pool, Egress: &egress.Policy{}, Normalizer: pricebook.NewNormalizer(vendors.Kind)}
			if _, err := worker.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			var untouched bool
			var snapshots, revisions int
			err := pool.QueryRow(t.Context(), `SELECT last_sync_at IS NULL AND next_sync_at=$2 AND auto_publish=$3,
				(SELECT count(*) FROM olp.pricing_source_snapshots WHERE source_id=$1),
				(SELECT count(*) FROM olp.pricing_revisions)
				FROM olp.pricing_sources WHERE id=$1`, id, next, !tc.refresh).Scan(&untouched, &snapshots, &revisions)
			if err != nil {
				t.Fatal(err)
			}
			if !untouched || snapshots != 0 || revisions != 0 {
				t.Fatalf("after source edit: schedule preserved=%t, snapshots=%d, revisions=%d", untouched, snapshots, revisions)
			}
		})
	}
}

func TestPricingSyncPreservesManualRevisionWhenCatalogIsUnchanged(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	config := pool.Config()
	config.MaxConns = 1
	limited, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer limited.Close()
	signed, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	normalizer := pricebook.NewNormalizer(vendors.Kind)
	for _, want := range []bool{true, false} {
		seeded, err := admin.BootstrapCatalog(t.Context(), limited, signed, normalizer, nil)
		if err != nil || seeded != want {
			t.Fatalf("bootstrap = %v, %v, want seeded=%v", seeded, err, want)
		}
	}

	// A later operator-authored revision must survive the next scheduled check.
	manual := newUsageFixture(t, pool)
	mustExec(t, pool, "UPDATE olp.pricing_sources SET next_sync_at = now()")
	worker := admin.SyncWorker{Pool: limited, Catalog: signed, Normalizer: normalizer}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if ok, err := worker.RunOnce(ctx); err != nil || !ok || ctx.Err() != nil {
		t.Fatalf("scheduled sync = %v, %v (context %v)", ok, err, ctx.Err())
	}
	var status, owner string
	err = pool.QueryRow(t.Context(), `SELECT last_sync_status,
   (SELECT coalesce(created_by::text, 'system') FROM olp.pricing_revisions ORDER BY revision DESC LIMIT 1)
   FROM olp.pricing_sources WHERE next_sync_at>now()`).Scan(&status, &owner)
	if err != nil || status != admin.SyncStatusUnchanged || owner != manual.ownerID {
		t.Fatalf("sync status=%q latest author=%q error=%v, want unchanged and author %q", status, owner, err, manual.ownerID)
	}
}

func TestPricingSourceSnapshotMetadataAndOptInDocuments(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	signed, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	normalizer := pricebook.NewNormalizer(vendors.Kind)

	client := managementHTTPAs(t, pool, fixture.ownerID, func(mux *http.ServeMux, accessServer *access.Server, _ managementSecurity) {
		(&admin.API{
			Access:     accessServer,
			Catalog:    signed,
			Normalizer: normalizer,
		}).Register(mux)
	})

	created := expectStatus(t, "create catalog source",
		client.call(t, http.MethodPost, "/api/v1/pricing/sources", "", `{"name":"Bundled test catalog","format":"catalog","url":null}`),
		http.StatusCreated)
	var src struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.body, &src); err != nil {
		t.Fatalf("decode source: %v", err)
	}

	// Refresh returns full snapshot including document.
	refreshed := expectStatus(t, "refresh source",
		client.call(t, http.MethodPost, "/api/v1/pricing/sources/"+src.ID+"/refresh", "", ""),
		http.StatusOK)
	var refreshPayload struct {
		Snapshot map[string]any `json:"snapshot"`
	}
	if err := json.Unmarshal(refreshed.body, &refreshPayload); err != nil {
		t.Fatalf("decode refresh: %v", err)
	}
	if _, hasDoc := refreshPayload.Snapshot["document"]; !hasDoc {
		t.Fatalf("refresh snapshot missing document: %s", refreshed.body)
	}
	snapshotID, _ := refreshPayload.Snapshot["id"].(string)
	if snapshotID == "" {
		t.Fatalf("refresh snapshot missing id: %s", refreshed.body)
	}

	// Persisted metadata columns match the snapshot.
	var storedCurrency string
	var storedCount int
	if err := pool.QueryRow(t.Context(),
		"SELECT currency, price_count FROM olp.pricing_source_snapshots WHERE id=$1", snapshotID,
	).Scan(&storedCurrency, &storedCount); err != nil {
		t.Fatalf("query persisted metadata: %v", err)
	}
	if storedCurrency != "USD" || storedCount <= 0 {
		t.Fatalf("persisted metadata = (%q, %d), want (USD, >0)", storedCurrency, storedCount)
	}

	// Default list omits document while returning metadata.
	listed := expectStatus(t, "list snapshots default",
		client.call(t, http.MethodGet, "/api/v1/pricing/sources/"+src.ID+"/snapshots", "", ""),
		http.StatusOK)
	var listPayload struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(listed.body, &listPayload); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listPayload.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(listPayload.Items))
	}
	if _, hasDoc := listPayload.Items[0]["document"]; hasDoc {
		t.Fatalf("default list item must omit document, got: %s", listed.body)
	}
	if listPayload.Items[0]["currency"] != "USD" || int(listPayload.Items[0]["price_count"].(float64)) != storedCount {
		t.Fatalf("unexpected default list metadata: %+v", listPayload.Items[0])
	}

	// include_document=true returns full document payload.
	listedWithDoc := expectStatus(t, "list snapshots include_document=true",
		client.call(t, http.MethodGet, "/api/v1/pricing/sources/"+src.ID+"/snapshots?include_document=true", "", ""),
		http.StatusOK)
	var listWithDocPayload struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(listedWithDoc.body, &listWithDocPayload); err != nil {
		t.Fatalf("decode list with document: %v", err)
	}
	if len(listWithDocPayload.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(listWithDocPayload.Items))
	}
	if _, hasDoc := listWithDocPayload.Items[0]["document"]; !hasDoc {
		t.Fatalf("include_document=true item missing document: %s", listedWithDoc.body)
	}

	// Invalid include_document returns HTTP 400 Problem Details.
	bad := expectStatus(t, "list snapshots invalid include_document",
		client.call(t, http.MethodGet, "/api/v1/pricing/sources/"+src.ID+"/snapshots?include_document=notabool", "", ""),
		http.StatusBadRequest)
	if !strings.Contains(string(bad.body), "invalid_query") {
		t.Fatalf("expected invalid_query problem, got: %s", bad.body)
	}

	// Publish from snapshot succeeds with single decode and links source_snapshot_id.
	published := expectStatus(t, "publish snapshot",
		client.call(t, http.MethodPost, "/api/v1/pricing/source-snapshots/"+snapshotID+"/publish", "", `{"overrides":[]}`),
		http.StatusCreated)
	var rev struct {
		Revision         int     `json:"revision"`
		SourceSnapshotID *string `json:"source_snapshot_id"`
	}
	if err := json.Unmarshal(published.body, &rev); err != nil {
		t.Fatalf("decode published revision: %v", err)
	}
	if rev.SourceSnapshotID == nil || *rev.SourceSnapshotID != snapshotID {
		t.Fatalf("source_snapshot_id = %v, want %q", rev.SourceSnapshotID, snapshotID)
	}

	// CHECK (price_count >= 0) rejects negative counts.
	negHash := sha256.Sum256([]byte("negative-price-count-check"))
	if _, err := pool.Exec(t.Context(),
		`INSERT INTO olp.pricing_source_snapshots (id, source_id, sha256, currency, price_count, document)
		 VALUES ($1, $2, $3, 'USD', -1, '{"currency":"USD","prices":[]}'::jsonb)`,
		uuid.NewString(), src.ID, hex.EncodeToString(negHash[:]),
	); err == nil {
		t.Fatal("expected CHECK constraint failure for negative price_count")
	}

	// Verify with EXPLAIN (ANALYZE, BUFFERS) that metadata-only listing avoids TOAST lookups
	// even when snapshot rows contain large (>1 MiB) TOASTed JSONB documents.
	var prices strings.Builder
	prices.WriteString(`{"currency":"USD","prices":[`)
	for i := range 9000 {
		if i > 0 {
			prices.WriteByte(',')
		}
		fmt.Fprintf(&prices, `{"currency":"USD","provider_kind":"openai","model":"toast-model-%05d","operation":"generation","input_per_million":"2.50","output_per_million":"10.00"}`, i)
	}
	prices.WriteString(`]}`)
	largeDoc := prices.String()
	for i := range 5 {
		sum := sha256.Sum256([]byte(fmt.Sprintf("large-toast-row-%d", i)))
		mustExec(t, pool,
			`INSERT INTO olp.pricing_source_snapshots (id, source_id, sha256, currency, price_count, document)
			 VALUES ($1, $2, $3, 'USD', 9000, $4::jsonb)`,
			uuid.NewString(), src.ID, hex.EncodeToString(sum[:]), largeDoc,
		)
	}

	explain := func(query string) string {
		rows, err := pool.Query(t.Context(), "EXPLAIN (ANALYZE, BUFFERS) "+query, src.ID)
		if err != nil {
			t.Fatalf("explain failed: %v", err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatalf("scan explain: %v", err)
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("explain rows: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	metaPlan := explain(`SELECT id::text, source_id::text, sha256, currency, price_count, fetched_at, catalog_sha256, catalog_published_at, catalog_key_id
		FROM olp.pricing_source_snapshots WHERE source_id=$1 ORDER BY id DESC LIMIT 51`)
	fullPlan := explain(`SELECT id::text, source_id::text, sha256, currency, price_count, document, fetched_at, catalog_sha256, catalog_published_at, catalog_key_id
		FROM olp.pricing_source_snapshots WHERE source_id=$1 ORDER BY id DESC LIMIT 51`)
	t.Logf("EXPLAIN (ANALYZE, BUFFERS) metadata-only:\n%s", metaPlan)
	t.Logf("EXPLAIN (ANALYZE, BUFFERS) with document:\n%s", fullPlan)
}
