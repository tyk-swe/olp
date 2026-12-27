package grants

import (
	"errors"
	"testing"
	"time"

	"github.com/tyk-swe/olp/plugin/abi"
)

func TestRefreshAttemptLifetimeExceedsRefreshAndStoreRetries(t *testing.T) {
	t.Parallel()

	var totalBackoff time.Duration
	for attempt, wait := 1, storeBackoff; attempt < storeAttempts; attempt, wait = attempt+1, 2*wait {
		totalBackoff += wait
	}
	worstCase := refreshTimeout + storeAttempts*storeTimeout + totalBackoff
	if refreshAttemptLifetime <= worstCase {
		t.Fatalf("refreshAttemptLifetime (%v) must exceed refreshTimeout + storeAttempts*storeTimeout + totalBackoff (%v)",
			refreshAttemptLifetime, worstCase)
	}
}

func TestRefresherDefaults(t *testing.T) {
	t.Parallel()

	var r Refresher
	if got := r.concurrency(); got != refreshConcurrency {
		t.Fatalf("default concurrency = %d, want %d", got, refreshConcurrency)
	}
	if got := r.timeout(); got != refreshTimeout {
		t.Fatalf("default timeout = %v, want %v", got, refreshTimeout)
	}

	custom := Refresher{Concurrency: 4, RefreshTimeout: 5 * time.Second}
	if got := custom.concurrency(); got != 4 {
		t.Fatalf("custom concurrency = %d, want 4", got)
	}
	if got := custom.timeout(); got != 5*time.Second {
		t.Fatalf("custom timeout = %v, want 5s", got)
	}
}

func TestCheckRefreshed(t *testing.T) {
	t.Parallel()

	g := &dueGrant{
		principal: "alice@example.com",
		facts:     map[string]string{"org": "acme"},
	}

	if err := checkRefreshed(g, abi.Grant{
		AccessToken: "tok",
		Principal:   "alice@example.com",
		Facts:       map[string]string{"org": "acme"},
		ExpiresIn:   3600,
	}); err != nil {
		t.Fatalf("valid refresh returned error: %v", err)
	}

	err := checkRefreshed(g, abi.Grant{
		AccessToken: "tok",
		Principal:   "bob@example.com",
		ExpiresIn:   3600,
	})
	if !errors.Is(err, errAnotherAccount) {
		t.Fatalf("different principal error = %v, want %v", err, errAnotherAccount)
	}

	err = checkRefreshed(g, abi.Grant{
		AccessToken: "tok",
		Facts:       map[string]string{"org": "other"},
		ExpiresIn:   3600,
	})
	if !errors.Is(err, errAnotherAccount) {
		t.Fatalf("different facts error = %v, want %v", err, errAnotherAccount)
	}
}
