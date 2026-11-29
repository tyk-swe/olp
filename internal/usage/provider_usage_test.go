package usage_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func TestObservedAttemptUsageTokenlessRetained(t *testing.T) {
	evidence := usage.ObservedAttemptUsage(&wire.Usage{}, true, "vector_store")
	if evidence.InputTokens != nil || evidence.OutputTokens != nil || !evidence.Evidence.Complete() || !evidence.Evidence.Observed() {
		t.Fatalf("retained usage not tokenless: %+v", evidence)
	}
	price := rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderKind: "openai", Model: "m", Operation: "vector_store", PerRequest: new("0.01")}})
	cost, ok := price.Cost(evidence, time.Now(), true, nil)
	if !ok || cost.String() != "0.01" {
		t.Fatalf("fixed fee not priced: %s ok=%v", cost.String(), ok)
	}
	generation := usage.ObservedAttemptUsage(&wire.Usage{}, true, "generation")
	if generation.InputTokens == nil || generation.OutputTokens == nil {
		t.Fatalf("generation usage lost token dimensions: %+v", generation)
	}
}

func TestObservedAttemptUsageDropsContradictoryShares(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		cached, audio int64
		wantCached    *int64
	}{
		{"cached above input", 12, 1, nil},
		{"modality above input", 4, 11, new(int64(4))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reported := &wire.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15, CachedInputTokens: &tc.cached, AudioInputTokens: &tc.audio}
			evidence := usage.ObservedAttemptUsage(reported, true, "generation")
			if _, err := usage.ValidateUsage(&evidence, 0); err != nil {
				t.Fatalf("accounting would discard the request: %v", err)
			}
			if !evidence.Evidence.Observed() || evidence.Evidence.Complete() || *evidence.InputTokens != 10 || *evidence.OutputTokens != 5 {
				t.Fatalf("totals = %+v, want observed incomplete usage with 10 and 5", evidence)
			}
			if !reflect.DeepEqual(evidence.CachedInputTokens, tc.wantCached) || evidence.AudioInputTokens != nil {
				t.Fatalf("shares = cached %v, audio %v", evidence.CachedInputTokens, evidence.AudioInputTokens)
			}
		})
	}
}
