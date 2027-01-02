package code

import (
	"context"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
)

func (f *Forwarder) codexPacerAccount(attempt *codeAttempt) (string, bool) {
	if f == nil || f.pacer == nil || attempt == nil || attempt.adapter != codemode.AdapterCodex || attempt.permit.Account.ID == "" {
		return "", false
	}
	return attempt.permit.Account.ID, true
}

func (f *Forwarder) paceCodex(ctx context.Context, attempt *codeAttempt) error {
	accountID, ok := f.codexPacerAccount(attempt)
	if !ok {
		return nil
	}
	delay := f.pacer.ReserveDelay(accountID, f.clock().UTC())
	if delay <= 0 {
		return nil
	}
	if err := f.sleep(ctx, delay); err != nil {
		return codemode.Refuse(502, "code_upstream_unavailable")
	}
	return nil
}

func (f *Forwarder) recordCodexSuccess(attempt *codeAttempt) {
	accountID, ok := f.codexPacerAccount(attempt)
	if !ok {
		return
	}
	f.pacer.RecordSuccess(accountID, f.clock().UTC())
}

func (f *Forwarder) recordCodexThrottle(attempt *codeAttempt, now, retryAt time.Time) {
	accountID, ok := f.codexPacerAccount(attempt)
	if !ok {
		return
	}
	f.pacer.RecordThrottle(accountID, now, retryAt)
}

func (f *Forwarder) escalateCodexCooldown(attempt *codeAttempt, c codeadapter.Classification, now time.Time) codeadapter.Classification {
	accountID, ok := f.codexPacerAccount(attempt)
	if !ok {
		return c
	}
	return f.pacer.EscalateCooldown(accountID, c, now)
}
