package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage/param"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func TestParseIncludePrices(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		query   string
		want    bool
		wantErr bool
	}{
		{name: "omitted defaults false", query: "", want: false},
		{name: "empty defaults false", query: "?include_prices=", want: false},
		{name: "explicit false", query: "?include_prices=false", want: false},
		{name: "explicit true", query: "?include_prices=true", want: true},
		{name: "invalid yes", query: "?include_prices=yes", wantErr: true},
		{name: "invalid number", query: "?include_prices=2", wantErr: true},
		{name: "invalid string", query: "?include_prices=nope", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/pricing/revisions"+tc.query, nil)
			got, err := parseBoolQuery(req, "include_prices")
			if tc.wantErr {
				p, ok := errors.AsType[*problem.Problem](err)
				if !ok || p.Status != http.StatusBadRequest || p.Code != "invalid_query" {
					t.Fatalf("parseBoolQuery(%q) error = %v, want 400 invalid_query", tc.query, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseBoolQuery(%q) unexpected error: %v", tc.query, err)
			}
			if got != tc.want {
				t.Fatalf("parseBoolQuery(%q) = %v, want %v", tc.query, got, tc.want)
			}
		})
	}
}

func TestParseRevisionListQuery(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/pricing/revisions?limit=10&cursor=7&include_prices=true", nil)
	got, err := parseRevisionListQuery(req)
	if err != nil {
		t.Fatalf("parseRevisionListQuery valid query error: %v", err)
	}
	if got.limit != 10 || got.before == nil || *got.before != 7 || !got.includePrices {
		t.Fatalf("parseRevisionListQuery = %+v, want limit=10 before=7 includePrices=true", got)
	}

	for _, tc := range []struct {
		query    string
		wantCode string
	}{
		{"?limit=0", "invalid_limit"},
		{"?cursor=abc", "invalid_cursor"},
		{"?include_prices=maybe", "invalid_query"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/pricing/revisions"+tc.query, nil)
		_, err := parseRevisionListQuery(req)
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != http.StatusBadRequest || p.Code != tc.wantCode {
			t.Fatalf("parseRevisionListQuery(%q) error = %v, want 400 %s", tc.query, err, tc.wantCode)
		}
	}
}

func TestPricingRevisionsSummaryPayloadSize(t *testing.T) {
	t.Parallel()

	const (
		pageSize        = 25
		pricesPerRev    = 751
		maxSummaryBytes = 10 * 1024 // 10 KiB
	)

	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	currency := "USD"
	sourceName := BundledCatalogSourceName
	inputRate, outputRate := "2.500000000000", "10.000000000000"

	templatePrices := make([]rates.Price, pricesPerRev)
	for i := range templatePrices {
		vendor := "openai"
		templatePrices[i] = rates.Price{
			ProviderKind: "openai",
			VendorID:     &vendor,
			Model:        fmt.Sprintf("model-%03d", i),
			Operation:    "generation",
			TokenRates: rates.TokenRates{
				InputPerMillion:  &inputRate,
				OutputPerMillion: &outputRate,
			},
			Currency: currency,
		}
	}

	summaries := make([]pricebook.RevisionSummary, pageSize)
	full := make([]pricebook.Revision, pageSize)
	for i := range pageSize {
		id := fmt.Sprintf("01990000-0000-7000-8000-%012d", i+1)
		snapID := fmt.Sprintf("01990000-0000-7000-9000-%012d", i+1)
		summaries[i] = pricebook.RevisionSummary{
			ID:               id,
			Revision:         pageSize - i,
			EffectiveAt:      now,
			CreatedAt:        now,
			SourceSnapshotID: &snapID,
			SourceName:       &sourceName,
			PriceCount:       pricesPerRev,
			Currency:         &currency,
		}
		full[i] = pricebook.Revision{
			RevisionSummary: summaries[i],
			Prices:          templatePrices,
		}
	}

	next := "1"
	summaryBytes, err := json.Marshal(param.Page[pricebook.RevisionSummary]{Items: summaries, NextCursor: &next})
	if err != nil {
		t.Fatalf("marshal summary page: %v", err)
	}
	fullBytes, err := json.Marshal(param.Page[pricebook.Revision]{Items: full, NextCursor: &next})
	if err != nil {
		t.Fatalf("marshal full page: %v", err)
	}

	t.Logf("limit=%d (%d prices/rev): summary=%d bytes (%.2f KiB), full=%d bytes (%.2f MiB)",
		pageSize, pricesPerRev, len(summaryBytes), float64(len(summaryBytes))/1024,
		len(fullBytes), float64(len(fullBytes))/(1024*1024))

	if len(summaryBytes) >= maxSummaryBytes {
		t.Fatalf("summary payload = %d bytes, want < %d bytes", len(summaryBytes), maxSummaryBytes)
	}
	if len(fullBytes) < 10*1024*1024 {
		t.Fatalf("expected full payload to exceed 10 MiB for baseline comparison, got %d bytes", len(fullBytes))
	}

	var decoded struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(summaryBytes, &decoded); err != nil {
		t.Fatalf("unmarshal summary payload: %v", err)
	}
	if _, hasPrices := decoded.Items[0]["prices"]; hasPrices {
		t.Fatal("summary payload must omit prices field")
	}
	if decoded.Items[0]["price_count"] != float64(pricesPerRev) || decoded.Items[0]["currency"] != currency {
		t.Fatalf("unexpected summary metadata: %v", decoded.Items[0])
	}
}
