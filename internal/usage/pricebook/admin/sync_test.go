package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
)

func TestValidateSyncInterval(t *testing.T) {
	t.Parallel()
	valid := []int{MinSyncIntervalSeconds, 3600, DefaultCatalogSyncIntervalSeconds, MaxSyncIntervalSeconds}
	for _, seconds := range valid {
		v := seconds
		if err := validateSyncInterval(&v); err != nil {
			t.Errorf("validateSyncInterval(%d) = %v, want nil", seconds, err)
		}
	}
	if err := validateSyncInterval(nil); err != nil {
		t.Errorf("validateSyncInterval(nil) = %v, want nil", err)
	}
	invalid := []int{-10, 0, 59, MaxSyncIntervalSeconds + 1}
	for _, seconds := range invalid {
		v := seconds
		err := validateSyncInterval(&v)
		refusal, ok := errors.AsType[*problem.Problem](err)
		if !ok || refusal.Status != http.StatusUnprocessableEntity || refusal.Field != "sync_interval_seconds" {
			t.Errorf("validateSyncInterval(%d) = %v, want 422 validation error", seconds, err)
		}
	}
}

func TestSyncIntervalNullableUnmarshal(t *testing.T) {
	t.Parallel()
	type payload struct {
		Interval nullable.Nullable[int] `json:"sync_interval_seconds"`
	}
	var omitted payload
	if err := json.Unmarshal([]byte(`{}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if omitted.Interval.IsSpecified() || httpkit.Pointer(omitted.Interval) != nil {
		t.Fatalf("omitted = %+v, want IsSpecified=false Pointer=nil", omitted.Interval)
	}

	var explicitNull payload
	if err := json.Unmarshal([]byte(`{"sync_interval_seconds":null}`), &explicitNull); err != nil {
		t.Fatal(err)
	}
	if !explicitNull.Interval.IsSpecified() || !explicitNull.Interval.IsNull() || httpkit.Pointer(explicitNull.Interval) != nil {
		t.Fatalf("explicitNull = %+v, want IsSpecified=true IsNull=true Pointer=nil", explicitNull.Interval)
	}

	var setVal payload
	if err := json.Unmarshal([]byte(`{"sync_interval_seconds":21600}`), &setVal); err != nil {
		t.Fatal(err)
	}
	ptr := httpkit.Pointer(setVal.Interval)
	if !setVal.Interval.IsSpecified() || setVal.Interval.IsNull() || ptr == nil || *ptr != 21600 {
		t.Fatalf("setVal = %+v, want IsSpecified=true Pointer=21600", setVal.Interval)
	}
}

func TestNextSyncTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	interval := 3600
	if got := nextSyncTime(now, false, &interval); got != nil {
		t.Fatalf("disabled source nextSyncTime = %v, want nil", got)
	}
	if got := nextSyncTime(now, true, nil); got != nil {
		t.Fatalf("nil interval nextSyncTime = %v, want nil", got)
	}
	got := nextSyncTime(now, true, &interval)
	want := now.Add(time.Hour)
	if got == nil || !got.Equal(want) {
		t.Fatalf("nextSyncTime = %v, want %v", got, want)
	}
}

func TestFetchCatalogVerifiesSignatureAndPublishedAt(t *testing.T) {
	t.Parallel()
	baseTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	olderDoc, olderSig, keys, _ := signedCatalog(t, baseTime.Add(-24*time.Hour))
	newerDoc, newerSig, newerKeys, _ := signedCatalog(t, baseTime.Add(24*time.Hour))
	embeddedDoc, embeddedSig, embeddedKeys, _ := signedCatalog(t, baseTime)
	embedded, err := catalog.Load(embeddedDoc, embeddedSig, embeddedKeys)
	if err != nil {
		t.Fatal(err)
	}

	var serveDoc, serveSig []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sig") {
			_, _ = w.Write(serveSig)
			return
		}
		_, _ = w.Write(serveDoc)
	}))
	defer server.Close()
	catalogURL := server.URL + "/catalog.json"

	t.Run("accepts valid newer signed catalog", func(t *testing.T) {
		serveDoc, serveSig = newerDoc, newerSig
		fetcher := sourceFetcher{
			Egress:      &egress.Policy{},
			Catalog:     embedded,
			CatalogKeys: newerKeys,
			Normalizer:  pricebook.NewNormalizer(vendors.Kind),
		}
		fetched, err := fetcher.fetchCatalog(t.Context(), &catalogURL)
		if err != nil {
			t.Fatalf("fetchCatalog failed: %v", err)
		}
		if fetched.Catalog == nil || len(fetched.Document.Prices) == 0 {
			t.Fatalf("unexpected fetched catalog: %+v", fetched)
		}
	})

	t.Run("rejects tampered signature", func(t *testing.T) {
		serveDoc = append([]byte(" "), newerDoc...)
		serveSig = newerSig
		fetcher := sourceFetcher{
			Egress:      &egress.Policy{},
			Catalog:     embedded,
			CatalogKeys: newerKeys,
			Normalizer:  pricebook.NewNormalizer(vendors.Kind),
		}
		_, err := fetcher.fetchCatalog(t.Context(), &catalogURL)
		refusal, ok := errors.AsType[*problem.Problem](err)
		if !ok || refusal.Code != "catalog_signature_invalid" {
			t.Fatalf("got %v, want catalog_signature_invalid", err)
		}
	})

	t.Run("rejects outdated catalog", func(t *testing.T) {
		serveDoc, serveSig = olderDoc, olderSig
		fetcher := sourceFetcher{
			Egress:      &egress.Policy{},
			Catalog:     embedded,
			CatalogKeys: keys,
			Normalizer:  pricebook.NewNormalizer(vendors.Kind),
		}
		_, err := fetcher.fetchCatalog(t.Context(), &catalogURL)
		refusal, ok := errors.AsType[*problem.Problem](err)
		if !ok || refusal.Code != "catalog_outdated" {
			t.Fatalf("got %v, want catalog_outdated", err)
		}
	})
}

type fakeRow struct {
	scan func(dest ...any) error
}

func (r fakeRow) Scan(dest ...any) error { return r.scan(dest...) }

type bootstrapFakeTx struct {
	pgx.Tx
	initialized      bool
	existingSourceID string
	execCalls        []string
	createdByArg     any
}

func (tx *bootstrapFakeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.execCalls = append(tx.execCalls, sql)
	if strings.Contains(sql, "INSERT INTO olp.pricing_revisions") && len(args) >= 4 {
		tx.createdByArg = args[3]
	}
	return pgconn.CommandTag{}, nil
}

func (tx *bootstrapFakeTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "EXISTS(SELECT 1 FROM olp.pricing_revisions)"):
		return fakeRow{scan: func(dest ...any) error {
			*(dest[0].(*bool)) = tx.initialized
			return nil
		}}
	case strings.Contains(sql, "FROM olp.pricing_sources WHERE name="):
		if tx.existingSourceID != "" {
			return fakeRow{scan: func(dest ...any) error {
				*(dest[0].(*string)) = tx.existingSourceID
				return nil
			}}
		}
		return fakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(sql, "INSERT INTO olp.pricing_source_snapshots"):
		return fakeRow{scan: func(dest ...any) error {
			*(dest[0].(*string)) = "01990000-0000-7000-8000-000000000099"
			return nil
		}}
	case strings.Contains(sql, "FROM olp.pricing_currency"):
		return fakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(sql, "COALESCE(MAX(revision), 0) + 1"):
		return fakeRow{scan: func(dest ...any) error {
			*(dest[0].(*int)) = 1
			return nil
		}}
	default:
		return fakeRow{scan: func(...any) error { return errors.New("unexpected query: " + sql) }}
	}
}

func TestHashSourceDocument(t *testing.T) {
	t.Parallel()
	const want = "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
	if got := hashSourceDocument([]byte("{}")); got != want {
		t.Fatalf("hashSourceDocument({}) = %q, want %q", got, want)
	}
}

func TestBootstrapCatalogTxUpdatesExistingSource(t *testing.T) {
	t.Parallel()
	doc, sig, keys, _ := signedCatalog(t, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	signed, err := catalog.Load(doc, sig, keys)
	if err != nil {
		t.Fatal(err)
	}
	tx := &bootstrapFakeTx{initialized: false, existingSourceID: "01990000-0000-7000-8000-000000000010"}
	seeded, rev, err := bootstrapCatalogTx(t.Context(), tx, signed, pricebook.NewNormalizer(vendors.Kind), time.Now().UTC())
	if err != nil {
		t.Fatalf("bootstrapCatalogTx error = %v", err)
	}
	if !seeded || rev.SourceSnapshotID == nil || *rev.SourceSnapshotID == "" {
		t.Fatalf("unexpected bootstrap result: seeded=%v snapshot=%v", seeded, rev.SourceSnapshotID)
	}
	var updatedSource, linkedRevision bool
	for _, sql := range tx.execCalls {
		if strings.Contains(sql, "UPDATE olp.pricing_sources") {
			updatedSource = true
		}
		if strings.Contains(sql, "UPDATE olp.pricing_revisions SET source_snapshot_id") {
			linkedRevision = true
		}
	}
	if !updatedSource || !linkedRevision {
		t.Fatalf("expected source status update and revision provenance link, got execCalls=%v", tx.execCalls)
	}
}

func TestBootstrapCatalogTxSkipsWhenInitialized(t *testing.T) {
	t.Parallel()
	signed, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	tx := &bootstrapFakeTx{initialized: true}
	seeded, _, err := bootstrapCatalogTx(t.Context(), tx, signed, pricebook.NewNormalizer(vendors.Kind), time.Now().UTC())
	if err != nil {
		t.Fatalf("bootstrapCatalogTx error = %v", err)
	}
	if seeded {
		t.Fatal("seeded = true, want false when pricing already initialized")
	}
	if len(tx.execCalls) != 1 || !strings.Contains(tx.execCalls[0], "pg_advisory_xact_lock") {
		t.Fatalf("unexpected exec calls when already initialized: %v", tx.execCalls)
	}
}

func TestBootstrapCatalogTxSeedsRevisionOneWithSystemAttribution(t *testing.T) {
	t.Parallel()
	doc, sig, keys, _ := signedCatalog(t, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	signed, err := catalog.Load(doc, sig, keys)
	if err != nil {
		t.Fatal(err)
	}
	tx := &bootstrapFakeTx{initialized: false}
	seeded, rev, err := bootstrapCatalogTx(t.Context(), tx, signed, pricebook.NewNormalizer(vendors.Kind), time.Now().UTC())
	if err != nil {
		t.Fatalf("bootstrapCatalogTx error = %v", err)
	}
	if !seeded {
		t.Fatal("seeded = false, want true")
	}
	if rev.Revision != 1 {
		t.Fatalf("revision = %d, want 1", rev.Revision)
	}
	if rev.CreatedBy != nil {
		t.Fatalf("revision.CreatedBy = %v, want nil for system attribution", *rev.CreatedBy)
	}
	if createdBy, ok := tx.createdByArg.(*string); !ok || createdBy != nil {
		t.Fatalf("stored created_by arg = %#v, want (*string)(nil)", tx.createdByArg)
	}
	if rev.SourceSnapshotID == nil || *rev.SourceSnapshotID == "" {
		t.Fatal("revision.SourceSnapshotID was not linked")
	}
}

func TestSyncErrorMessage(t *testing.T) {
	t.Parallel()
	const detail = "The catalog is older than one this source already took."
	p := problem.Fail(422, "catalog_outdated", detail)
	if got := syncErrorMessage(p); got != detail {
		t.Fatalf("syncErrorMessage(problem) = %q, want %q", got, detail)
	}
	longErr := errors.New(strings.Repeat("x", maxSyncErrorLen+50))
	if got := syncErrorMessage(longErr); len(got) != maxSyncErrorLen {
		t.Fatalf("len(syncErrorMessage(long)) = %d, want %d", len(got), maxSyncErrorLen)
	}
}
