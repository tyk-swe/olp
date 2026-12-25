package quota

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/identity/authority"
)

func TestReserveModelEnforcesExhaustedModelAndAllowsUncapped(t *testing.T) {
	t.Parallel()

	keyID := uuid.NewString()
	rpm := int64(2)
	auth := authority.Authority{
		ID:       keyID,
		LookupID: "keylookup",
		Policy: authority.KeyPolicy{
			ModelLimits: authority.ModelLimits{
				"gpt-4o": {RequestsPerMinute: &rpm},
			},
		},
	}

	store := &quotaStore{
		deny: ":rate",
		held: map[string]int{},
	}
	adm := testAdmission(t, store)

	// 1. Exhausted model returns HTTP 429 identifying model_limits.gpt-4o.
	capped := auth.LimitsForModel("default", "gpt-4o")
	lease, faultErr := adm.ReserveModel(context.Background(), capped, KeyRequest{
		Tokens: 100,
		TTL:    time.Minute,
	})
	if lease != nil {
		t.Fatalf("expected nil lease when model limit is exhausted")
	}
	if faultErr == nil {
		t.Fatalf("expected fault error when model limit is exhausted")
	}
	if faultErr.Status != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", faultErr.Status)
	}
	if faultErr.Param == nil || *faultErr.Param != "model_limits.gpt-4o" {
		t.Fatalf("param = %v, want model_limits.gpt-4o", faultErr.Param)
	}
	if !strings.Contains(faultErr.Message, "gpt-4o") {
		t.Fatalf("message = %q, expected to mention gpt-4o", faultErr.Message)
	}

	// 2. Uncapped fallback model on the same key succeeds with no reservation needed.
	uncapped := auth.LimitsForModel("default", "gpt-4o-mini")
	lease, faultErr = adm.ReserveModel(context.Background(), uncapped, KeyRequest{
		Tokens: 100,
	})
	if faultErr != nil || lease != nil {
		t.Fatalf("expected (nil, nil) for uncapped model, got (%v, %v)", lease, faultErr)
	}
}
