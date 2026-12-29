package pricebook

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func samplePriceEntry() rates.Price {
	rate := "1.5"
	return rates.Price{ProviderKind: "openai", Model: "gpt-test", Operation: "generation",
		TokenRates: rates.TokenRates{InputPerMillion: &rate}, Currency: "USD"}
}

func sampleVendorKind(vendor string) (string, bool) {
	kinds := map[string]string{"openai": "openai", "acme": "openai_compatible"}
	kind, ok := kinds[vendor]
	return kind, ok
}

func TestPriceValidationRejectsUnusableEntries(t *testing.T) {
	unknownVendor, mismatchedVendor := "nowhere", "acme"
	badProvider := "not-a-uuid"
	zero := "0"
	for _, c := range []struct {
		name   string
		mutate func(*rates.Price)
	}{
		{"an unknown connector kind", func(p *rates.Price) { p.ProviderKind = "quantum" }},
		{"an unknown operation", func(p *rates.Price) { p.Operation = "telepathy" }},
		{"a blank model", func(p *rates.Price) { p.Model = "   " }},
		{"a two letter currency", func(p *rates.Price) { p.Currency = "US" }},
		{"a non alphabetic currency", func(p *rates.Price) { p.Currency = "U$D" }},
		{"no rate at all", func(p *rates.Price) { p.InputPerMillion = nil }},
		{"a cached rate without an input rate", func(p *rates.Price) {
			p.InputPerMillion, p.CachedInputPerMillion = nil, &zero
			p.OutputPerMillion = &zero
		}},
		{"an unknown vendor", func(p *rates.Price) { p.VendorID = &unknownVendor }},
		{"a vendor from another connector", func(p *rates.Price) { p.VendorID = &mismatchedVendor }},
		{"a malformed provider override", func(p *rates.Price) { p.ProviderID = &badProvider }},
	} {
		t.Run(c.name, func(t *testing.T) {
			entry := samplePriceEntry()
			c.mutate(&entry)
			_, _, err := ValidatePrices([]rates.Price{entry}, NewNormalizer(sampleVendorKind))
			if err == nil {
				t.Fatal("the entry was accepted")
			}
			var invalid *problem.Problem
			if !errors.As(err, &invalid) || invalid.Status != 422 || invalid.Code != "validation_failed" || invalid.Field == "" {
				t.Fatalf("error = %v, want a 422 validation_failed problem", err)
			}
		})
	}
}

type cardRevisionTx struct {
	pgx.Tx
	execError error
	row       pgx.Row
}

func (tx cardRevisionTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, tx.execError
}

func (tx cardRevisionTx) QueryRow(context.Context, string, ...any) pgx.Row { return tx.row }

type pricingFailureRow struct{ err error }

func (row pricingFailureRow) Scan(...any) error { return row.err }

type pricingCurrencyRow string

func (row pricingCurrencyRow) Scan(destinations ...any) error {
	if len(destinations) != 1 {
		return errors.New("expected one currency destination")
	}
	currency, ok := destinations[0].(*string)
	if !ok {
		return errors.New("expected a string currency destination")
	}
	*currency = string(row)
	return nil
}

func TestCardRevisionRespectsCurrencyFailures(t *testing.T) {
	storeFailure := errors.New("currency write unavailable")
	readFailure := errors.New("currency state unavailable")
	for _, tc := range []struct {
		name     string
		explicit bool
		tx       cardRevisionTx
		want     error
	}{
		{"first currency write failure", true, cardRevisionTx{execError: storeFailure, row: pricingFailureRow{pgx.ErrNoRows}}, storeFailure},
		{"currency read failure", true, cardRevisionTx{row: pricingFailureRow{readFailure}}, readFailure},
		{"markup-only bypasses currency", false, cardRevisionTx{execError: storeFailure, row: pricingFailureRow{readFailure}}, readFailure},
		{"conflicting currency", true, cardRevisionTx{row: pricingCurrencyRow("EUR")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prices := func() []rates.Price {
				if tc.explicit {
					return []rates.Price{samplePriceEntry()}
				}
				return nil
			}()
			_, err := CreateCardRevision(t.Context(), tc.tx, ids.New(), ids.New(), "1", time.Now().UTC(), prices, "USD", NewNormalizer(sampleVendorKind))
			if tc.want != nil {
				if !errors.Is(err, tc.want) {
					t.Fatalf("currency failure = %v, want %v", err, tc.want)
				}
				return
			}
			var invalid *problem.Problem
			if !errors.As(err, &invalid) || invalid.Status != 422 || invalid.Code != "validation_failed" || invalid.Field == "" {
				t.Fatalf("currency conflict = %v, want a 422 validation_failed problem", err)
			}
		})
	}
}

type fakeRows struct {
	pgx.Rows
	rows  [][]any
	index int
	err   error
}

func (f *fakeRows) Close() {}

func (f *fakeRows) Err() error { return f.err }

func (f *fakeRows) Next() bool {
	if f.index >= len(f.rows) {
		return false
	}
	f.index++
	return true
}

func (f *fakeRows) Scan(dest ...any) error {
	row := f.rows[f.index-1]
	if len(dest) != len(row) {
		return errors.New("unexpected scan destination count")
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = row[i].(string)
		case **string:
			if row[i] == nil {
				*d = nil
			} else {
				v := row[i].(string)
				*d = &v
			}
		case *int:
			*d = row[i].(int)
		case *time.Time:
			*d = row[i].(time.Time)
		case *[]byte:
			if row[i] == nil {
				*d = nil
			} else {
				*d = row[i].([]byte)
			}
		default:
			return errors.New("unsupported fake scan destination")
		}
	}
	return nil
}

type fakeQueryer struct {
	queries []string
	args    [][]any
	results []*fakeRows
	row     pgx.Row
}

func (f *fakeQueryer) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	f.queries = append(f.queries, sql)
	f.args = append(f.args, args)
	idx := len(f.queries) - 1
	if idx >= len(f.results) {
		return &fakeRows{}, nil
	}
	return f.results[idx], nil
}

func (f *fakeQueryer) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	f.queries = append(f.queries, sql)
	f.args = append(f.args, args)
	if f.row != nil {
		return f.row
	}
	return pricingFailureRow{pgx.ErrNoRows}
}

func (f *fakeQueryer) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func sampleJoinedPriceRow(revID string, rev int, effectiveAt, createdAt time.Time, model, inputRate, currency string) []any {
	// 7 revision columns + p.provider_id + 27 PriceRowColumns = 35 columns
	row := make([]any, 35)
	row[0] = revID
	row[1] = rev
	row[2] = effectiveAt
	row[3] = nil // created_by
	row[4] = createdAt
	row[5] = nil // source_snapshot_id
	row[6] = nil // source_name
	row[7] = nil // provider_id
	// PriceRowColumns:
	// 0: provider_kind, 1: vendor_id, 2: model, 3: operation, 4: input_per_million,
	// 5: cached_input_per_million, 6: cache_write_input_per_million, 7: cache_write_5m_input_per_million,
	// 8: cache_write_1h_input_per_million, 9: output_per_million, 10: audio_input_per_million,
	// 11: cached_audio_input_per_million, 12: audio_output_per_million, 13: image_input_per_million,
	// 14: cached_image_input_per_million, 15: image_output_per_million, 16: unit_price, 17: per_request,
	// 18: batch_multiplier, 19: tool_calls, 20: tiers, 21: windows, 22: currency,
	// 23: training_per_million, 24: storage_per_gib_day, 25: cache_storage_per_million_token_hour, 26: container_per_session
	row[8] = "openai"
	row[10] = model
	row[11] = "generation"
	row[12] = inputRate
	row[30] = currency
	return row
}

func TestListRevisionSummariesDoesNotJoinPriceColumnsAndPaginates(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	q := &fakeQueryer{
		results: []*fakeRows{{
			rows: [][]any{
				{"rev-3", 3, now, nil, now, "snap-3", "Bundled reference catalog", 751, "USD"},
				{"rev-2", 2, now, "user-1", now, nil, nil, 0, nil},
				{"rev-1", 1, now, nil, now, "snap-1", "Bundled reference catalog", 750, "USD"},
			},
		}},
	}

	items, next, err := ListRevisionSummaries(t.Context(), q, nil, 2)
	if err != nil {
		t.Fatalf("ListRevisionSummaries error: %v", err)
	}
	if len(q.queries) != 1 {
		t.Fatalf("expected 1 query, got %d", len(q.queries))
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if next == nil || *next != "2" {
		t.Fatalf("next cursor = %v, want 2", next)
	}
	if items[0].PriceCount != 751 || items[0].Currency == nil || *items[0].Currency != "USD" {
		t.Fatalf("items[0] summary = (%d, %v), want (751, USD)", items[0].PriceCount, items[0].Currency)
	}
	if items[0].EffectiveAt.Location() != time.UTC || items[0].CreatedAt.Location() != time.UTC {
		t.Fatalf("timestamps were not normalized to UTC: %+v", items[0])
	}
	if items[1].PriceCount != 0 || items[1].Currency != nil {
		t.Fatalf("items[1] summary = (%d, %v), want (0, nil)", items[1].PriceCount, items[1].Currency)
	}
}

func TestGetRevisionReturnsFullPricesAndErrNoRowsWhenMissing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("found", func(t *testing.T) {
		q := &fakeQueryer{
			results: []*fakeRows{{
				rows: [][]any{
					sampleJoinedPriceRow("rev-1", 1, now, now, "gpt-4o", "2.50", "USD"),
					sampleJoinedPriceRow("rev-1", 1, now, now, "gpt-4o-mini", "0.15", "USD"),
				},
			}},
		}
		rev, err := GetRevision(t.Context(), q, "rev-1")
		if err != nil {
			t.Fatalf("GetRevision error: %v", err)
		}
		if rev.ID != "rev-1" || rev.PriceCount != 2 || rev.Currency == nil || *rev.Currency != "USD" {
			t.Fatalf("unexpected revision metadata: %+v", rev)
		}
		if len(rev.Prices) != 2 || rev.Prices[0].Model != "gpt-4o" || rev.Prices[1].Model != "gpt-4o-mini" {
			t.Fatalf("unexpected prices: %+v", rev.Prices)
		}
	})

	t.Run("not found", func(t *testing.T) {
		q := &fakeQueryer{results: []*fakeRows{{}}}
		_, err := GetRevision(t.Context(), q, "rev-missing")
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("GetRevision missing error = %v, want pgx.ErrNoRows", err)
		}
	})
}

func TestGetCardRevisionReturnsNotFoundWhenMissing(t *testing.T) {
	t.Parallel()
	q := &fakeQueryer{row: pricingFailureRow{pgx.ErrNoRows}}
	_, err := GetCardRevision(t.Context(), q, ids.New(), ids.New())
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("GetCardRevision missing error = %v, want pgx.ErrNoRows", err)
	}
}

func TestListRevisionsGroupsPricesAndPaginates(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	emptyRow := make([]any, 35)
	emptyRow[0], emptyRow[1], emptyRow[2], emptyRow[4] = "rev-2", 2, now, now
	q := &fakeQueryer{
		results: []*fakeRows{{
			rows: [][]any{
				sampleJoinedPriceRow("rev-3", 3, now, now, "gpt-4o", "2.50", "USD"),
				sampleJoinedPriceRow("rev-3", 3, now, now, "gpt-4o-mini", "0.15", "USD"),
				emptyRow,
				sampleJoinedPriceRow("rev-1", 1, now, now, "gpt-4o", "2.00", "USD"),
			},
		}},
	}
	items, next, err := ListRevisions(t.Context(), q, nil, 2)
	if err != nil {
		t.Fatalf("ListRevisions error: %v", err)
	}
	if len(items) != 2 || next == nil || *next != "2" {
		t.Fatalf("ListRevisions = (%d items, next=%v), want (2, 2)", len(items), next)
	}
	if items[0].PriceCount != 2 || items[0].Currency == nil || *items[0].Currency != "USD" || items[0].EffectiveAt.Location() != time.UTC {
		t.Fatalf("unexpected items[0]: %+v", items[0])
	}
	if items[1].Prices == nil || len(items[1].Prices) != 0 || items[1].PriceCount != 0 || items[1].Currency != nil {
		t.Fatalf("unexpected empty revision items[1]: %+v", items[1])
	}
}

func TestListCardRevisionsPaginatesAndDerivesPriceMetadata(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("summaries", func(t *testing.T) {
		q := &fakeQueryer{
			results: []*fakeRows{{
				rows: [][]any{
					{"cr-3", "card-1", 3, "1.1", now, 2, "USD", now, "user-1"},
					{"cr-2", "card-1", 2, "1.0", now, 0, nil, now, "user-1"},
					{"cr-1", "card-1", 1, "1.0", now, 1, "USD", now, "user-1"},
				},
			}},
		}
		items, next, err := ListCardRevisionSummaries(t.Context(), q, "card-1", nil, 2)
		if err != nil {
			t.Fatalf("ListCardRevisionSummaries error: %v", err)
		}
		if len(items) != 2 || next == nil || *next != "2" || items[0].ID != "cr-3" || items[1].ID != "cr-2" {
			t.Fatalf("unexpected summary page: items=%+v next=%v", items, next)
		}
	})

	t.Run("full", func(t *testing.T) {
		priceRow := make([]any, 29)
		priceRow[0] = "cr-3"
		priceRow[2] = "openai"
		priceRow[4] = "gpt-4o"
		priceRow[5] = "generation"
		priceRow[6] = "2.50"
		priceRow[24] = "USD"
		q := &fakeQueryer{
			results: []*fakeRows{
				{rows: [][]any{
					{"cr-3", "card-1", 3, "1.1", now, now, "user-1"},
					{"cr-2", "card-1", 2, "1.0", now, now, "user-1"},
					{"cr-1", "card-1", 1, "1.0", now, now, "user-1"},
				}},
				{rows: [][]any{priceRow}},
			},
		}
		items, next, err := ListCardRevisions(t.Context(), q, "card-1", nil, 2)
		if err != nil {
			t.Fatalf("ListCardRevisions error: %v", err)
		}
		if len(items) != 2 || next == nil || *next != "2" {
			t.Fatalf("ListCardRevisions = (%d items, next=%v), want (2, 2)", len(items), next)
		}
		if items[0].PriceCount != 1 || items[0].Currency == nil || *items[0].Currency != "USD" || len(items[0].Prices) != 1 {
			t.Fatalf("unexpected items[0]: %+v", items[0])
		}
		if items[1].Prices == nil || len(items[1].Prices) != 0 || items[1].PriceCount != 0 || items[1].Currency != nil {
			t.Fatalf("unexpected empty prices items[1]: %+v", items[1])
		}
	})
}
