package allowance

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
)

func TestFetchForAdapterRejectsEveryUnqualifiedAdapterBeforeAnyRead(t *testing.T) {
	reader := &Reader{}
	for _, adapter := range []code.Adapter{code.AdapterZAICoding, code.AdapterKimiCode, code.AdapterQwenTokenPlan, code.AdapterClaude, code.AdapterOpenCodeGo, code.AdapterOpenDesignGo, code.AdapterAntigravity, ""} {
		allowance, parsed, err := reader.fetchForAdapter(context.Background(), adapter, DueAccount{}, time.Now())
		if !errors.Is(err, errAllowanceReadUnqualified) {
			t.Errorf("adapter %q: err = %v, want errAllowanceReadUnqualified", adapter, err)
		}
		if parsed || len(allowance.Windows) != 0 || allowance.Credits != nil {
			t.Errorf("adapter %q: allowance = %+v parsed %v, want no observation", adapter, allowance, parsed)
		}
	}
}
