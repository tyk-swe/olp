package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/management"
)

func TestParseIncludeDocument(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		query   string
		want    bool
		wantErr bool
	}{
		{name: "omitted defaults false", query: "", want: false},
		{name: "empty defaults false", query: "?include_document=", want: false},
		{name: "explicit false", query: "?include_document=false", want: false},
		{name: "explicit true", query: "?include_document=true", want: true},
		{name: "invalid yes", query: "?include_document=yes", wantErr: true},
		{name: "invalid number", query: "?include_document=2", wantErr: true},
		{name: "invalid string", query: "?include_document=nope", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/pricing/sources/01990000-0000-7000-8000-000000000001/snapshots"+tc.query, nil)
			got, err := parseIncludeDocument(req)
			if tc.wantErr {
				p, ok := errors.AsType[*problem.Problem](err)
				if !ok || p.Status != http.StatusBadRequest || p.Code != "invalid_query" {
					t.Fatalf("parseIncludeDocument(%q) error = %v, want 400 invalid_query", tc.query, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseIncludeDocument(%q) unexpected error: %v", tc.query, err)
			}
			if got != tc.want {
				t.Fatalf("parseIncludeDocument(%q) = %v, want %v", tc.query, got, tc.want)
			}
		})
	}
}

func TestScanSnapshotMetaOmitsDocumentWithoutUnmarshal(t *testing.T) {
	t.Parallel()

	fetchedAt := time.Date(2026, 6, 1, 12, 30, 0, 0, time.FixedZone("UTC+2", 2*3600))
	publishedAt := time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC)
	catSHA := strings.Repeat("b", 64)
	catKey := "key-1"

	row := fakeRow{scan: func(dest ...any) error {
		if len(dest) != 9 {
			return fmt.Errorf("expected 9 scan destinations, got %d", len(dest))
		}
		*(dest[0].(*string)) = "01990000-0000-7000-8000-000000000001"
		*(dest[1].(*string)) = "01990000-0000-7000-8000-000000000002"
		*(dest[2].(*string)) = strings.Repeat("a", 64)
		*(dest[3].(*string)) = "USD"
		*(dest[4].(*int)) = 42
		*(dest[5].(*time.Time)) = fetchedAt
		*(dest[6].(**string)) = &catSHA
		*(dest[7].(**time.Time)) = &publishedAt
		*(dest[8].(**string)) = &catKey
		return nil
	}}

	snap, err := scanSnapshotMeta(row)
	if err != nil {
		t.Fatalf("scanSnapshotMeta error: %v", err)
	}
	if snap.Currency != "USD" || snap.PriceCount != 42 {
		t.Fatalf("metadata = (%q, %d), want (USD, 42)", snap.Currency, snap.PriceCount)
	}
	if snap.Document != nil {
		t.Fatalf("snap.Document = %s, want nil", snap.Document)
	}
	if snap.Catalog == nil || snap.Catalog.KeyID != "key-1" || snap.Catalog.SHA256 != catSHA {
		t.Fatalf("unexpected catalog: %+v", snap.Catalog)
	}

	encoded, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if _, exists := payload["document"]; exists {
		t.Fatalf("expected document key to be omitted from JSON, got: %s", encoded)
	}
	if payload["currency"] != "USD" || payload["price_count"] != float64(42) {
		t.Fatalf("unexpected JSON metadata: %v", payload)
	}
}

func TestScanSnapshotReadsPersistedMetadataWithoutDecodingDocument(t *testing.T) {
	t.Parallel()

	// Intentionally non-sourceDocument JSON proves scanSnapshot does NOT call json.Unmarshal
	// on document to compute currency or price_count.
	rawDoc := []byte(`{"not_a_price_list":true}`)
	fetchedAt := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	row := fakeRow{scan: func(dest ...any) error {
		if len(dest) != 10 {
			return fmt.Errorf("expected 10 scan destinations, got %d", len(dest))
		}
		*(dest[0].(*string)) = "01990000-0000-7000-8000-000000000001"
		*(dest[1].(*string)) = "01990000-0000-7000-8000-000000000002"
		*(dest[2].(*string)) = strings.Repeat("c", 64)
		*(dest[3].(*string)) = "EUR"
		*(dest[4].(*int)) = 7
		*(dest[5].(*[]byte)) = rawDoc
		*(dest[6].(*time.Time)) = fetchedAt
		*(dest[7].(**string)) = nil
		*(dest[8].(**time.Time)) = nil
		*(dest[9].(**string)) = nil
		return nil
	}}

	snap, err := scanSnapshot(row)
	if err != nil {
		t.Fatalf("scanSnapshot error: %v", err)
	}
	if snap.Currency != "EUR" || snap.PriceCount != 7 {
		t.Fatalf("metadata = (%q, %d), want (EUR, 7)", snap.Currency, snap.PriceCount)
	}
	if string(snap.Document) != string(rawDoc) {
		t.Fatalf("document = %s, want %s", snap.Document, rawDoc)
	}

	encoded, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if _, exists := payload["document"]; !exists {
		t.Fatalf("expected document key in JSON when populated, got: %s", encoded)
	}
}

type captureSnapshotQueryer struct {
	database.Queryer
	lastSQL  string
	lastArgs []any
	row      pgx.Row
}

func (c *captureSnapshotQueryer) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.lastSQL = sql
	c.lastArgs = args
	return c.row
}

func TestUpsertSourceSnapshotWritesMetadataColumns(t *testing.T) {
	t.Parallel()

	inputA, inputB := "2.50", "0.15"
	doc := sourceDocument{
		Currency: "USD",
		Prices: []rates.Price{
			{Currency: "USD", ProviderKind: "openai", Model: "gpt-4o", Operation: "generation", TokenRates: rates.TokenRates{InputPerMillion: &inputA}},
			{Currency: "USD", ProviderKind: "openai", Model: "gpt-4o-mini", Operation: "generation", TokenRates: rates.TokenRates{InputPerMillion: &inputB}},
		},
	}
	encoded := encodeSourceDocument(doc)
	sum := hashSourceDocument(encoded)

	t.Run("upsertSourceSnapshotID", func(t *testing.T) {
		q := &captureSnapshotQueryer{
			row: fakeRow{scan: func(dest ...any) error {
				*(dest[0].(*string)) = "01990000-0000-7000-8000-000000000011"
				return nil
			}},
		}
		id, err := upsertSourceSnapshotID(t.Context(), q, "01990000-0000-7000-8000-000000000001", sum, doc, encoded, nil)
		if err != nil {
			t.Fatalf("upsertSourceSnapshotID error: %v", err)
		}
		if id != "01990000-0000-7000-8000-000000000011" {
			t.Fatalf("id = %q", id)
		}
		if len(q.lastArgs) != 9 {
			t.Fatalf("got %d SQL args, want 9", len(q.lastArgs))
		}
		if q.lastArgs[3] != "USD" || q.lastArgs[4] != 2 {
			t.Fatalf("metadata args = (%v, %v), want (USD, 2)", q.lastArgs[3], q.lastArgs[4])
		}
	})

	t.Run("upsertSourceSnapshot", func(t *testing.T) {
		q := &captureSnapshotQueryer{
			row: fakeRow{scan: func(dest ...any) error {
				*(dest[0].(*string)) = "01990000-0000-7000-8000-000000000012"
				*(dest[1].(*string)) = "01990000-0000-7000-8000-000000000001"
				*(dest[2].(*string)) = sum
				*(dest[3].(*string)) = "USD"
				*(dest[4].(*int)) = 2
				*(dest[5].(*[]byte)) = encoded
				*(dest[6].(*time.Time)) = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
				*(dest[7].(**string)) = nil
				*(dest[8].(**time.Time)) = nil
				*(dest[9].(**string)) = nil
				return nil
			}},
		}
		snap, err := upsertSourceSnapshot(t.Context(), q, "01990000-0000-7000-8000-000000000001", sum, doc, encoded, nil)
		if err != nil {
			t.Fatalf("upsertSourceSnapshot error: %v", err)
		}
		if snap.Currency != "USD" || snap.PriceCount != 2 || len(snap.Document) == 0 {
			t.Fatalf("unexpected snapshot: %+v", snap)
		}
		if len(q.lastArgs) != 9 || q.lastArgs[3] != "USD" || q.lastArgs[4] != 2 {
			t.Fatalf("unexpected args: %v", q.lastArgs)
		}
	})
}

func TestPricingSourceSnapshotOpenAPIContract(t *testing.T) {
	t.Parallel()

	var doc struct {
		Paths map[string]struct {
			Get struct {
				Parameters []struct {
					Name   string `json:"name"`
					In     string `json:"in"`
					Schema struct {
						Type    string          `json:"type"`
						Default json.RawMessage `json:"default"`
					} `json:"schema"`
				} `json:"parameters"`
			} `json:"get"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	path, ok := doc.Paths["/api/v1/pricing/sources/{pricing_source_id}/snapshots"]
	if !ok {
		t.Fatal("missing snapshots path in management.json")
	}
	foundInclude := false
	for _, p := range path.Get.Parameters {
		if p.Name == "include_document" && p.In == "query" {
			foundInclude = true
			if p.Schema.Type != "boolean" || string(p.Schema.Default) != "false" {
				t.Fatalf("include_document schema = %+v, want boolean with default=false", p.Schema)
			}
		}
	}
	if !foundInclude {
		t.Fatal("missing include_document query parameter on list_pricing_source_snapshots")
	}

	summary, ok := doc.Components.Schemas["PricingSourceSnapshotSummary"]
	if !ok {
		t.Fatal("missing PricingSourceSnapshotSummary schema")
	}
	if _, hasDoc := summary.Properties["document"]; !hasDoc {
		t.Fatal("PricingSourceSnapshotSummary must declare optional document property")
	}
	if slices.Contains(summary.Required, "document") {
		t.Fatal("PricingSourceSnapshotSummary must not require document")
	}

	full, ok := doc.Components.Schemas["PricingSourceSnapshot"]
	if !ok {
		t.Fatal("missing PricingSourceSnapshot schema")
	}
	if !slices.Contains(full.Required, "document") {
		t.Fatal("PricingSourceSnapshot (used by refresh) must still require document")
	}
}

func buildLargeSnapshotDocument(t testing.TB, targetBytes int) (sourceDocument, []byte) {
	t.Helper()
	inputRate := "2.50"
	outputRate := "10.00"
	doc := sourceDocument{
		Currency: "USD",
		Prices:   make([]rates.Price, 0, targetBytes/120),
	}
	for i := 0; ; i++ {
		doc.Prices = append(doc.Prices, rates.Price{
			Currency:     "USD",
			ProviderKind: "openai",
			Model:        fmt.Sprintf("benchmark-model-%05d", i),
			Operation:    "generation",
			TokenRates: rates.TokenRates{
				InputPerMillion:  &inputRate,
				OutputPerMillion: &outputRate,
			},
		})
		if len(doc.Prices)%256 == 0 {
			encoded := encodeSourceDocument(doc)
			if len(encoded) >= targetBytes {
				return doc, encoded
			}
		}
	}
}

func legacyScanSnapshot(row pgx.Row) (SourceSnapshot, error) {
	var snapshot SourceSnapshot
	var document []byte
	var catalogSHA256, catalogKeyID *string
	var catalogPublishedAt *time.Time
	err := row.Scan(&snapshot.ID, &snapshot.SourceID, &snapshot.SHA256,
		&document, &snapshot.FetchedAt, &catalogSHA256, &catalogPublishedAt, &catalogKeyID)
	if err != nil {
		return snapshot, err
	}
	populateSnapshotMetadata(&snapshot, catalogSHA256, catalogKeyID, catalogPublishedAt)
	snapshot.Document = json.RawMessage(document)
	var doc sourceDocument
	if err = json.Unmarshal(document, &doc); err != nil {
		return snapshot, errors.New("stored pricing source snapshot is invalid")
	}
	snapshot.Currency = doc.Currency
	snapshot.PriceCount = len(doc.Prices)
	return snapshot, nil
}

func BenchmarkSnapshotList(b *testing.B) {
	for _, tc := range []struct {
		name     string
		rows     int
		docBytes int
	}{
		{name: "50rows_1MiB", rows: 50, docBytes: 1 << 20},
		{name: "200rows_1MiB", rows: 200, docBytes: 1 << 20},
		{name: "50rows_4MiB", rows: 50, docBytes: 3900 << 10},
	} {
		doc, encoded := buildLargeSnapshotDocument(b, tc.docBytes)
		sum := hashSourceDocument(encoded)
		fetchedAt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		priceCount := len(doc.Prices)

		b.Run(tc.name+"/default_metadata_only", func(b *testing.B) {
			b.ReportAllocs()
			var responseBytes int64
			for b.Loop() {
				items := make([]SourceSnapshot, 0, tc.rows)
				for i := range tc.rows {
					row := fakeRow{scan: func(dest ...any) error {
						*(dest[0].(*string)) = fmt.Sprintf("01990000-0000-7000-8000-%012d", i)
						*(dest[1].(*string)) = "01990000-0000-7000-8000-000000000001"
						*(dest[2].(*string)) = sum
						*(dest[3].(*string)) = doc.Currency
						*(dest[4].(*int)) = priceCount
						*(dest[5].(*time.Time)) = fetchedAt
						*(dest[6].(**string)) = nil
						*(dest[7].(**time.Time)) = nil
						*(dest[8].(**string)) = nil
						return nil
					}}
					item, err := scanSnapshotMeta(row)
					if err != nil {
						b.Fatal(err)
					}
					items = append(items, item)
				}
				body := httpkit.ListPage(items, database.Pagination{Limit: tc.rows}, func(s SourceSnapshot) string { return s.ID })
				out, err := json.Marshal(body)
				if err != nil {
					b.Fatal(err)
				}
				responseBytes = int64(len(out))
			}
			b.ReportMetric(float64(responseBytes), "response_bytes/op")
		})

		b.Run(tc.name+"/include_document_true", func(b *testing.B) {
			b.ReportAllocs()
			var responseBytes int64
			for b.Loop() {
				items := make([]SourceSnapshot, 0, tc.rows)
				for i := range tc.rows {
					row := fakeRow{scan: func(dest ...any) error {
						*(dest[0].(*string)) = fmt.Sprintf("01990000-0000-7000-8000-%012d", i)
						*(dest[1].(*string)) = "01990000-0000-7000-8000-000000000001"
						*(dest[2].(*string)) = sum
						*(dest[3].(*string)) = doc.Currency
						*(dest[4].(*int)) = priceCount
						*(dest[5].(*[]byte)) = encoded
						*(dest[6].(*time.Time)) = fetchedAt
						*(dest[7].(**string)) = nil
						*(dest[8].(**time.Time)) = nil
						*(dest[9].(**string)) = nil
						return nil
					}}
					item, err := scanSnapshot(row)
					if err != nil {
						b.Fatal(err)
					}
					items = append(items, item)
				}
				body := httpkit.ListPage(items, database.Pagination{Limit: tc.rows}, func(s SourceSnapshot) string { return s.ID })
				out, err := json.Marshal(body)
				if err != nil {
					b.Fatal(err)
				}
				responseBytes = int64(len(out))
			}
			b.ReportMetric(float64(responseBytes), "response_bytes/op")
		})

		b.Run(tc.name+"/legacy_decode_all", func(b *testing.B) {
			b.ReportAllocs()
			var responseBytes int64
			for b.Loop() {
				items := make([]SourceSnapshot, 0, tc.rows)
				for i := range tc.rows {
					row := fakeRow{scan: func(dest ...any) error {
						*(dest[0].(*string)) = fmt.Sprintf("01990000-0000-7000-8000-%012d", i)
						*(dest[1].(*string)) = "01990000-0000-7000-8000-000000000001"
						*(dest[2].(*string)) = sum
						*(dest[3].(*[]byte)) = encoded
						*(dest[4].(*time.Time)) = fetchedAt
						*(dest[5].(**string)) = nil
						*(dest[6].(**time.Time)) = nil
						*(dest[7].(**string)) = nil
						return nil
					}}
					item, err := legacyScanSnapshot(row)
					if err != nil {
						b.Fatal(err)
					}
					items = append(items, item)
				}
				body := httpkit.ListPage(items, database.Pagination{Limit: tc.rows}, func(s SourceSnapshot) string { return s.ID })
				out, err := json.Marshal(body)
				if err != nil {
					b.Fatal(err)
				}
				responseBytes = int64(len(out))
			}
			b.ReportMetric(float64(responseBytes), "response_bytes/op")
		})
	}
}

func BenchmarkSnapshotPublishDecode(b *testing.B) {
	doc, encoded := buildLargeSnapshotDocument(b, 2<<20)
	sum := hashSourceDocument(encoded)
	fetchedAt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	priceCount := len(doc.Prices)

	b.Run("single_decode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			row := fakeRow{scan: func(dest ...any) error {
				*(dest[0].(*string)) = "01990000-0000-7000-8000-000000000001"
				*(dest[1].(*string)) = "01990000-0000-7000-8000-000000000002"
				*(dest[2].(*string)) = sum
				*(dest[3].(*string)) = doc.Currency
				*(dest[4].(*int)) = priceCount
				*(dest[5].(*[]byte)) = encoded
				*(dest[6].(*time.Time)) = fetchedAt
				*(dest[7].(**string)) = nil
				*(dest[8].(**time.Time)) = nil
				*(dest[9].(**string)) = nil
				return nil
			}}
			snap, err := scanSnapshot(row)
			if err != nil {
				b.Fatal(err)
			}
			var parsed sourceDocument
			if err := json.Unmarshal(snap.Document, &parsed); err != nil {
				b.Fatal(err)
			}
			if len(parsed.Prices) != priceCount {
				b.Fatalf("prices = %d, want %d", len(parsed.Prices), priceCount)
			}
		}
	})

	b.Run("legacy_double_decode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			row := fakeRow{scan: func(dest ...any) error {
				*(dest[0].(*string)) = "01990000-0000-7000-8000-000000000001"
				*(dest[1].(*string)) = "01990000-0000-7000-8000-000000000002"
				*(dest[2].(*string)) = sum
				*(dest[3].(*[]byte)) = encoded
				*(dest[4].(*time.Time)) = fetchedAt
				*(dest[5].(**string)) = nil
				*(dest[6].(**time.Time)) = nil
				*(dest[7].(**string)) = nil
				return nil
			}}
			snap, err := legacyScanSnapshot(row)
			if err != nil {
				b.Fatal(err)
			}
			var parsed sourceDocument
			if err := json.Unmarshal(snap.Document, &parsed); err != nil {
				b.Fatal(err)
			}
			if len(parsed.Prices) != priceCount {
				b.Fatalf("prices = %d, want %d", len(parsed.Prices), priceCount)
			}
		}
	})
}
