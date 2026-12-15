package accounting

import (
	"bytes"
	"strings"
	"testing"
)

func TestReservationPricing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		price  *string
		state  PricingState
		amount string
	}{{nil, PricingUnpriced, "0"}, {new("0.000"), PricingFree, "0.000"}, {new("0.000001"), PricingPriced, "0.000001"}} {
		r := Reservation{UnitPrice: tc.price}
		if PricingStateFor(tc.price) != tc.state || r.Amount() != tc.amount {
			t.Errorf("price %s: %s %s", tc.amount, PricingStateFor(tc.price), r.Amount())
		}
	}
}

func TestEvidenceDigestCanonicalHex(t *testing.T) {
	t.Parallel()

	digest := strings.Repeat("af", 32)
	if b, ok := ParseEvidenceDigest(digest); !ok || !bytes.Equal(b, bytes.Repeat([]byte{0xaf}, 32)) {
		t.Fatalf("decoded %x", b)
	}
	for _, bad := range []string{strings.ToUpper(digest), digest[2:], digest + "00", "zz" + digest[2:], digest[1:]} {
		if b, ok := ParseEvidenceDigest(bad); ok || b != nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
