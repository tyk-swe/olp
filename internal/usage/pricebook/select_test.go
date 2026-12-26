package pricebook

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/usage"
)

func TestExplicitChargeWithoutProviderPriceKeepsCurrency(t *testing.T) {
	t.Parallel()
	in := pricingInputs{
		rateCardRevisionID: new("card-revision"),
		explicitDoc:        []byte(`{"input_per_million":2.50,"currency":"EUR"}`),
	}
	u := usage.AttemptUsage{
		Evidence:        usage.EvidenceObservedComplete,
		UsageQuantities: usage.UsageQuantities{InputTokens: new(int64(1_000_000))},
	}
	for _, forStorage := range []bool{false, true} {
		got, err := evaluatePricingInputs(in, u, time.Time{}, true, forStorage)
		if err != nil {
			t.Fatal(err)
		}
		if got.Complete || got.EstimatedCost != nil || got.PricingRevisionID != nil {
			t.Fatalf("forStorage=%t: operator cost must stay unpriced", forStorage)
		}
		if got.Charge == nil || got.Currency == nil {
			t.Errorf("forStorage=%t: expected both charge and currency", forStorage)
		} else if *got.Charge != "2.5" || *got.Currency != "EUR" {
			t.Errorf("forStorage=%t: got charge %s %s, want 2.5 EUR", forStorage, *got.Charge, *got.Currency)
		}
	}
}

func TestAttemptRoutingReadsThePricingPin(t *testing.T) {
	t.Parallel()
	revision := "018f3a5c-0000-7000-8000-00000000000a"
	pinned := "018f3a5c-0000-7000-8000-00000000000b"
	policy := func(raw string) *json.RawMessage {
		message := json.RawMessage(raw)
		return &message
	}
	cases := []struct {
		name       string
		routing    *usage.Routing
		wantPinned bool
		wantVendor string
		wantErr    bool
	}{
		{name: "an attempt without routing has no pin"},
		{name: "routing alone pins nothing",
			routing: &usage.Routing{ProviderRevisionID: revision}},
		{name: "a recorded pricing revision pins the catalogue",
			routing:    &usage.Routing{ProviderRevisionID: revision, PricingRevisionID: &pinned},
			wantPinned: true},
		{name: "a policy may pin pricing without naming a revision",
			routing: &usage.Routing{ProviderRevisionID: revision,
				Policy: policy(`{"pricing_pinned":true,"vendor_id":"google"}`)},
			wantPinned: true, wantVendor: "google"},
		{name: "an unpinned policy carries only its vendor",
			routing: &usage.Routing{ProviderRevisionID: revision,
				Policy: policy(`{"pricing_pinned":false,"vendor_id":"openai"}`)},
			wantVendor: "openai"},
		{name: "a malformed policy is not guessed at",
			routing: &usage.Routing{ProviderRevisionID: revision, Policy: policy(`{"pricing_pinned":`)},
			wantErr: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pin, err := attemptRouting(&usage.Attempt{Routing: test.routing})
			if test.wantErr {
				if !errors.Is(err, usage.ErrInvalidEvent) {
					t.Fatalf("error = %v, want ErrInvalidEvent", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("attemptRouting: %v", err)
			}
			if pin.pinned != test.wantPinned {
				t.Fatalf("pinned = %v, want %v", pin.pinned, test.wantPinned)
			}
			vendor := ""
			if pin.vendorID != nil {
				vendor = *pin.vendorID
			}
			if vendor != test.wantVendor {
				t.Fatalf("vendor = %q, want %q", vendor, test.wantVendor)
			}
			if test.routing == nil {
				if pin.providerRevisionID != nil {
					t.Fatalf("provider revision = %v, want nil", *pin.providerRevisionID)
				}
				return
			}
			if pin.providerRevisionID == nil || *pin.providerRevisionID != revision {
				t.Fatalf("provider revision = %v, want %s", pin.providerRevisionID, revision)
			}
		})
	}
}

func TestPinnedCacheMissesBeforeEffectiveAt(t *testing.T) {
	t.Parallel()
	rev := "rev-effective-check"
	prev := "prev-effective-check"
	key, ok := pinnedCacheKey("prov-effective", "gpt-5", "chat", routingPin{
		pinned:             true,
		pricingRevisionID:  &rev,
		providerRevisionID: &prev,
		discountPinned:     true,
		rateCardPinned:     true,
		commitmentPinned:   true,
	})
	if !ok {
		t.Fatal("expected cacheable key")
	}
	effectiveAt := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	if _, err := storePinnedPricing(key, pricingInputs{pricingRevisionID: &rev}, effectiveAt); err != nil {
		t.Fatalf("storePinnedPricing: %v", err)
	}
	if _, hit := loadPinnedPricing(key, effectiveAt.Add(-time.Second)); hit {
		t.Fatal("cache hit for observedAt before revision effective_at")
	}
	if _, hit := loadPinnedPricing(key, effectiveAt); !hit {
		t.Fatal("cache missed for observedAt equal to revision effective_at")
	}
	if _, hit := loadPinnedPricing(key, effectiveAt.Add(time.Minute)); !hit {
		t.Fatal("cache missed for observedAt after revision effective_at")
	}
}
