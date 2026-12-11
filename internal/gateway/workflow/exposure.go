package workflow

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
)

const SessionExposureWindow = time.Hour

type exposures struct {
	mu   sync.Mutex
	held map[string]time.Time
}

func (e *Engine) SessionExposureHeld(ctx context.Context, keyID string) (bool, *fault.Error) {
	if e.localExposureHeld(keyID) {
		return true, nil
	}
	if e.Ledger == nil || e.Ledger.Session == nil {
		return false, nil
	}
	held, err := e.Ledger.HasUnknownDebit(ctx, keyID, SessionExposureWindow)
	if err != nil {
		return false, fault.ServerError(http.StatusInternalServerError, "debit_ledger_unavailable", "The durable debit ledger is unavailable, so unresolved session exposure cannot be checked.")
	}
	return held, nil
}

func (e *Engine) HoldSessionExposure(keyID string, until time.Time) {
	e.exposures.mu.Lock()
	defer e.exposures.mu.Unlock()
	if e.exposures.held == nil {
		e.exposures.held = map[string]time.Time{}
	}
	now := e.Now()
	for key, expiry := range e.exposures.held {
		if now.After(expiry) {
			delete(e.exposures.held, key)
		}
	}
	if current, ok := e.exposures.held[keyID]; !ok || until.After(current) {
		e.exposures.held[keyID] = until
	}
}

func (e *Engine) localExposureHeld(keyID string) bool {
	e.exposures.mu.Lock()
	defer e.exposures.mu.Unlock()
	until, ok := e.exposures.held[keyID]
	if !ok {
		return false
	}
	if e.Now().After(until) {
		delete(e.exposures.held, keyID)
		return false
	}
	return true
}
