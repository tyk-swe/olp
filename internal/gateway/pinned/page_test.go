package pinned

import (
	"fmt"
	"sync"
	"testing"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func TestPageConcurrentAccessRace(t *testing.T) {
	t.Parallel()
	page := NewPage(nil, authority.Authority{}, "openai", "req-1")
	one, ok := rates.ParseCost("1")
	if !ok {
		t.Fatal("parse cost 1 failed")
	}
	two, ok := rates.ParseCost("2")
	if !ok {
		t.Fatal("parse cost 2 failed")
	}
	unit := quota.Bounds{Cost: one, Charge: two}

	const workers = 16
	const perWorker = 50
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := range workers {
		go func(id int) {
			defer wg.Done()
			slug := fmt.Sprintf("route-%d", id%4)
			for range perWorker {
				fact := &events.AttemptFact{}
				page.Answered(slug, func() *events.AttemptFact { return fact })
				page.Spent(slug, unit)
			}
		}(w)
	}
	wg.Wait()

	var totalCost, totalCharge rates.Cost
	for i := range 4 {
		slug := fmt.Sprintf("route-%d", i)
		acct := page.routes[slug]
		if acct == nil || acct.lastRead == nil {
			t.Fatalf("route %s missing account", slug)
		}
		totalCost = totalCost.Add(acct.actual.Cost)
		totalCharge = totalCharge.Add(acct.actual.Charge)
	}
	wantCost, _ := rates.ParseCost(fmt.Sprintf("%d", workers*perWorker))
	wantCharge, _ := rates.ParseCost(fmt.Sprintf("%d", 2*workers*perWorker))
	if totalCost.String() != wantCost.String() || totalCharge.String() != wantCharge.String() {
		t.Fatalf("totals = (%s, %s), want (%s, %s)", totalCost, totalCharge, wantCost, wantCharge)
	}
	page.Settle(t.Context())
}
