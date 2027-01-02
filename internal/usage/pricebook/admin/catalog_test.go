package admin

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/signing"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
)

// TestEmbeddedCatalogMapsToValidPrices proves the catalog this release ships
// becomes a snapshot an operator can publish: every price valid, within the
// revision and snapshot bounds, and every alias its own row.
func TestEmbeddedCatalogMapsToValidPrices(t *testing.T) {
	signed, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	doc, skipped := catalogDocument(signed.Catalog, pricebook.NewNormalizer(vendors.Kind))
	if len(skipped) != 0 {
		t.Fatalf("this build cannot store %d prices of its own catalog, first %+v", len(skipped), skipped[0])
	}
	normalized, currency, err := pricebook.ValidatePrices(doc.Prices, pricebook.NewNormalizer(vendors.Kind))
	if err != nil {
		t.Fatal(err)
	}
	if currency != signed.Catalog.Currency || len(normalized) > pricebook.MaxRevisionPrices {
		t.Fatalf("%d prices in %s", len(normalized), currency)
	}
	doc.Prices = normalized
	if size := len(encodeSourceDocument(doc)); size > maxSourceDocumentBytes {
		t.Fatalf("the catalog snapshot is %d bytes, over the %d snapshot limit", size, maxSourceDocumentBytes)
	}
	names := 0
	for _, vendor := range signed.Catalog.Vendors {
		for _, model := range vendor.Models {
			names += len(model.Prices) * (1 + len(model.Aliases))
		}
	}
	if len(doc.Prices) != names {
		t.Fatalf("mapped %d prices for %d priced names", len(doc.Prices), names)
	}
}

func TestPricingQuoteRejectsInvalidUsage(t *testing.T) {
	t.Parallel()
	for _, quantities := range []string{`{"input_tokens":10,"cached_input_tokens":11}`, `null`} {
		t.Run(quantities, func(t *testing.T) {
			body := `{"provider_id":"01990000-0000-7000-8000-000000000004","model":"test","operation":"generation","usage":` + quantities + `}`
			req := httptest.NewRequest(http.MethodPost, "/api/v1/pricing/quote", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			_, err := (&API{}).quotePricing(req, authz.Principal{})
			refusal, ok := errors.AsType[*problem.Problem](err)
			if !ok || refusal.Status != http.StatusUnprocessableEntity || refusal.Field != "usage" {
				t.Fatalf("got %v, want a validation error for usage", err)
			}
		})
	}
}

func TestCatalogWindowsAgreeWithPriceRevisions(t *testing.T) {
	published := time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC)
	document, _, _, _ := signedCatalog(t, published)
	period := func(start, end string, days ...int) catalog.WindowPeriod {
		return catalog.WindowPeriod{Start: start, End: end, Days: days, Multiplier: "1"}
	}
	periods := func(count int) []catalog.WindowPeriod {
		return slices.Collect(func(yield func(catalog.WindowPeriod) bool) {
			for index := range count {
				start := published.Add(time.Duration(index) * 30 * time.Minute)
				if !yield(period(start.Format("15:04"), start.Add(30*time.Minute).Format("15:04"), 1)) {
					return
				}
			}
		})
	}
	for _, tc := range []struct {
		name    string
		periods []catalog.WindowPeriod
		valid   bool
	}{
		{"full day", []catalog.WindowPeriod{period("00:00", "24:00", 1)}, true},
		{"adjacent", []catalog.WindowPeriod{period("09:00", "12:00", 1), period("12:00", "15:00", 1)}, true},
		{"different days", []catalog.WindowPeriod{period("09:00", "12:00", 1), period("09:00", "12:00", 2)}, true},
		{"overlap", []catalog.WindowPeriod{period("09:00", "12:00", 1), period("11:00", "15:00", 1)}, false},
		{"midnight start", []catalog.WindowPeriod{period("24:00", "24:00", 1)}, false},
		{"late end", []catalog.WindowPeriod{period("09:00", "24:01", 1)}, false},
		{"short hour", []catalog.WindowPeriod{period("9:00", "12:00", 1)}, false},
		{"duplicate day", []catalog.WindowPeriod{period("09:00", "12:00", 1, 1)}, false},
		{"no periods", []catalog.WindowPeriod{}, false},
		{"period limit", periods(32), true},
		{"too many periods", periods(33), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, err := catalog.Decode(document)
			if err != nil {
				t.Fatal(err)
			}
			fixture.Vendors[0].Models[0].Prices[0].Windows = &catalog.Windows{TimeZone: time.UTC.String(), Periods: tc.periods}
			catalogErr, pricingErr := catalogPriceValidation(t, fixture)
			if (catalogErr == nil) != tc.valid || (pricingErr == nil) != tc.valid {
				t.Fatalf("catalog error = %v, pricing error = %v", catalogErr, pricingErr)
			}
		})
	}
}

func TestCatalogTiersAgreeWithPriceRevisions(t *testing.T) {
	document, _, _, _ := signedCatalog(t, time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC))
	rate := catalog.Decimal("2")
	tier := func(threshold int64) catalog.Tier {
		return catalog.Tier{AboveInputTokens: threshold, TokenRates: catalog.TokenRates{InputPerMillion: &rate, OutputPerMillion: &rate}}
	}
	tiers := func(count int) []catalog.Tier {
		return slices.Collect(func(yield func(catalog.Tier) bool) {
			for index := range count {
				if !yield(tier(int64(index + 1))) {
					return
				}
			}
		})
	}
	for _, tc := range []struct {
		name  string
		tiers []catalog.Tier
		valid bool
	}{
		{"no tiers", nil, true},
		{"one tier", []catalog.Tier{tier(1)}, true},
		{"tier limit", tiers(8), true},
		{"too many tiers", tiers(9), false},
		{"zero threshold", []catalog.Tier{tier(0)}, false},
		{"unordered", []catalog.Tier{tier(2), tier(1)}, false},
		{"missing rate", []catalog.Tier{{AboveInputTokens: 1, TokenRates: catalog.TokenRates{InputPerMillion: &rate}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, err := catalog.Decode(document)
			if err != nil {
				t.Fatal(err)
			}
			fixture.Vendors[0].Models[0].Prices[0].Tiers = tc.tiers
			catalogErr, pricingErr := catalogPriceValidation(t, fixture)
			if (catalogErr == nil) != tc.valid || (pricingErr == nil) != tc.valid {
				t.Fatalf("catalog error = %v, pricing error = %v", catalogErr, pricingErr)
			}
		})
	}
}

func catalogPriceValidation(t *testing.T, fixture *catalog.Catalog) (error, error) {
	t.Helper()
	catalogErr := fixture.Validate()
	doc, skipped := catalogDocument(fixture, pricebook.NewNormalizer(vendors.Kind))
	if len(skipped) != 0 {
		t.Fatalf("unexpected skipped catalog price: %+v", skipped)
	}
	_, _, pricingErr := pricebook.ValidatePrices(doc.Prices, pricebook.NewNormalizer(vendors.Kind))
	return catalogErr, pricingErr
}

func signedCatalog(t *testing.T, published time.Time) ([]byte, []byte, signing.Keyring, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	provenance := catalog.Provenance{SourceURL: "https://example.test/pricing", ObservedAt: published}
	three := catalog.Decimal("3")
	document, err := catalog.Encode(&catalog.Catalog{APIVersion: catalog.APIVersion, PublishedAt: published, Currency: "USD", Vendors: []catalog.Vendor{{ID: "anthropic", Name: "Anthropic", Models: []catalog.Model{{
		ID: "claude-test", InputModalities: []string{"text"}, OutputModalities: []string{"text"}, Provenance: provenance,
		Prices: []catalog.Price{{Operation: "generation", TokenRates: catalog.TokenRates{InputPerMillion: &three, OutputPerMillion: &three}, Unrepresentable: []catalog.Unrepresentable{}, Provenance: provenance}},
	}}}}})
	if err != nil {
		t.Fatal(err)
	}
	signature, err := signing.Sign(nil, "test-release", private, document)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := signing.NewKeyring(signing.Key{ID: "test-release", Public: public})
	if err != nil {
		t.Fatal(err)
	}
	return document, signature, keys, private
}

func TestPricingSourceAcceptsJSONWithMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", strings.TrimPrefix(r.URL.Path, "/"))
		_, _ = w.Write([]byte(`{"notes":"fixture","currency":"USD","prices":[{"provider_kind":"openai","model":"m","operation":"generation","per_request":"1","currency":"USD"}]}`))
	}))
	defer server.Close()
	api := API{Egress: &egress.Policy{}, Normalizer: pricebook.NewNormalizer(vendors.Kind)}
	for _, kind := range []string{"text/plain", "application/octet-stream"} {
		fetched, err := api.fetcher().fetchPriceDocument(t.Context(), server.URL+"/"+kind)
		if err != nil || len(fetched.Document.Prices) != 1 {
			t.Errorf("fetch %s: %v", kind, err)
		}
	}
}
