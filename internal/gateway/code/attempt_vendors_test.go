package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/client"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

func glmAttempt(t *testing.T, ledger *fakeCodeLedger, now time.Time, path string) *codeAttempt {
	t.Helper()
	vendor, ok := adapter.Lookup(code.AdapterZAICoding)
	if !ok {
		t.Fatal("glm vendor missing")
	}
	endpoint, ok := vendor.Endpoint(path)
	if !ok {
		t.Fatal("glm endpoint missing")
	}
	server := &Forwarder{now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil)), admitter: ledger, observer: ledger}
	return &codeAttempt{
		attemptSpec: attemptSpec{
			forwarder:   server,
			permit:      sessions.Permit{InitialRecovery: true, Account: code.Account{ID: "account"}, Attempt: code.Attempt{ID: "attempt"}},
			config:      routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.ZAIProfile}},
			endpoint:    endpoint,
			model:       "glm-model",
			publicModel: "glm-model",
		},
		observer: codeObserver(endpoint, 1),
	}
}

func TestCodeAttemptGLMMessagesQuota429WritesCredentialCooldownWithVendorReset(t *testing.T) {
	// Source: https://docs.z.ai/api-reference/api-code (fetched 2026-11-05), code 1316.
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour)
	ledger := &fakeCodeLedger{}
	attempt := glmAttempt(t, ledger, now, "v1/messages")
	attempt.response(t.Context(), 429, http.Header{"Retry-After": {"120"}})
	attempt.observe(t.Context(), attempt.observer.Unary([]byte(`{"error":{"code":"1316","message":"Usage limit reached for the past 5 hours. Insufficient balance for extra usage. Resets at `+reset.Format(time.RFC3339)+`."}}`)))
	attempt.finish(t.Context())
	if len(ledger.cooldowns) != 1 {
		t.Fatalf("cooldowns = %+v, want one credential cooldown", ledger.cooldowns)
	}
	got := ledger.cooldowns[0]
	if got.account != "account" || got.classification.Class != code.CooldownQuota || got.classification.Scope != adapter.ScopeCredential || got.classification.Envelope != "glm_1316" || !got.classification.RetryAt.Equal(reset) {
		t.Fatalf("cooldown = %+v", got)
	}
}

func TestCodeAttemptGLMExpiry429WritesNoHealthOrCooldown(t *testing.T) {
	// Source: https://docs.z.ai/api-reference/api-code (fetched 2026-11-05), code 1309.
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ledger := &fakeCodeLedger{}
	attempt := glmAttempt(t, ledger, now, "v1/chat/completions")
	attempt.response(t.Context(), 429, http.Header{"Retry-After": {"120"}})
	attempt.observe(t.Context(), attempt.observer.Unary([]byte(`{"error":{"code":"1309","message":"Your GLM Coding Plan package has expired"}}`)))
	attempt.finish(t.Context())
	if len(ledger.health) != 0 {
		t.Fatalf("expiry 429 wrote health %+v, want none", ledger.health)
	}
	if len(ledger.cooldowns) != 0 {
		t.Fatalf("expiry 429 wrote cooldowns %+v, want none", ledger.cooldowns)
	}
}

func TestCodeAttemptGLMQuotaDoesNotRecoverWithoutNonexecutionProof(t *testing.T) {
	// Source: https://docs.z.ai/api-reference/api-code (fetched 2026-11-05), code 1308.
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour)
	route := code.Route{InitialRecoveryAttempts: 1}
	proven := glmAttempt(t, &fakeCodeLedger{}, now, "v1/chat/completions")
	response := &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"1308","message":"Usage limit reached for 5 hours. Your limit will reset at ` + reset.Format(time.RFC3339) + `"}}`))}
	recovery, err := proven.recover(t.Context(), response, route, nil, false)
	if err != nil || recovery != nil {
		t.Fatalf("recover(quota) = %+v, %v, want no replay", recovery, err)
	}
	ambiguous := glmAttempt(t, &fakeCodeLedger{}, now, "v1/chat/completions")
	response = &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"1308","message":"Usage limit reached for 5 hours. Your limit will reset at ` + reset.Format(time.RFC3339) + `"},"extra":1}`))}
	recovery, err = ambiguous.recover(t.Context(), response, route, nil, false)
	if err != nil || recovery != nil {
		t.Fatalf("recover(ambiguous) = %+v, %v, want no replay", recovery, err)
	}
}

func qwenAttempt(t *testing.T, ledger *fakeCodeLedger, now time.Time, anchor *string) *codeAttempt {
	t.Helper()
	vendor, ok := adapter.Lookup(code.AdapterQwenTokenPlan)
	if !ok {
		t.Fatal("qwen vendor missing")
	}
	endpoint, ok := vendor.Endpoint("v1/messages")
	if !ok {
		t.Fatal("qwen messages endpoint missing")
	}
	server := &Forwarder{now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil)), admitter: ledger, observer: ledger}
	return &codeAttempt{
		attemptSpec: attemptSpec{
			forwarder:   server,
			permit:      sessions.Permit{InitialRecovery: true, Account: code.Account{ID: "account", CycleAnchor: anchor}, Attempt: code.Attempt{ID: "attempt"}},
			config:      routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.QwenTokenPlanProfile}},
			endpoint:    endpoint,
			model:       "qwen-model",
			publicModel: "qwen-model",
		},
		observer: codeObserver(endpoint, 1),
	}
}

func TestCodeAttemptQwenQuotaCooldownUsesCycleAnchorReset(t *testing.T) {
	// Source: https://www.alibabacloud.com/help/en/model-studio/token-plan-team-faq (fetched 2026-11-05), 429 insufficient_quota resets next subscription month.
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	anchor := "2026-01-15"
	ledger := &fakeCodeLedger{}
	attempt := qwenAttempt(t, ledger, now, &anchor)
	attempt.response(t.Context(), 429, http.Header{})
	attempt.observe(t.Context(), attempt.observer.Unary([]byte(`{"error":{"code":"insufficient_quota","message":"Your token-plan quota has been exhausted."}}`)))
	attempt.finish(t.Context())
	if len(ledger.cooldowns) != 1 {
		t.Fatalf("cooldowns = %+v, want one credential cooldown", ledger.cooldowns)
	}
	got := ledger.cooldowns[0]
	want := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	if got.classification.Envelope != "qwen_insufficient_quota" || got.classification.Class != code.CooldownQuota || !got.classification.RetryAt.Equal(want) {
		t.Fatalf("cooldown = %+v, want retry at %s", got, want)
	}
}

func TestCodeAttemptQwenQuotaCooldownShortVendorRetryAfterDoesNotShortenAnchorReset(t *testing.T) {
	// Source: https://www.alibabacloud.com/help/en/model-studio/token-plan-team-faq (fetched 2026-11-05), 429 insufficient_quota resets next subscription month, so a shorter vendor Retry-After never shortens the monthly reset.
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	anchor := "2026-01-15"
	want := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	ledger := &fakeCodeLedger{}
	attempt := qwenAttempt(t, ledger, now, &anchor)
	attempt.response(t.Context(), 429, http.Header{"Retry-After": {"3600"}})
	attempt.observe(t.Context(), attempt.observer.Unary([]byte(`{"error":{"code":"insufficient_quota","message":"Your token-plan quota has been exhausted."}}`)))
	attempt.finish(t.Context())
	if len(ledger.cooldowns) != 1 || !ledger.cooldowns[0].classification.RetryAt.Equal(want) {
		t.Fatalf("cooldowns = %+v, want anchor reset %s over one hour retry-after", ledger.cooldowns, want)
	}
	longLedger := &fakeCodeLedger{}
	longAttempt := qwenAttempt(t, longLedger, now, &anchor)
	longAttempt.response(t.Context(), 429, http.Header{"Retry-After": {"2592000"}})
	longAttempt.observe(t.Context(), longAttempt.observer.Unary([]byte(`{"error":{"code":"insufficient_quota","message":"Your token-plan quota has been exhausted."}}`)))
	longAttempt.finish(t.Context())
	if len(longLedger.cooldowns) != 1 || !longLedger.cooldowns[0].classification.RetryAt.Equal(now.Add(30*24*time.Hour)) {
		t.Fatalf("cooldowns = %+v, want later vendor retry-after over anchor reset", longLedger.cooldowns)
	}
}

func TestCodeAttemptQwenQuotaCooldownWithoutAnchorKeepsFallback(t *testing.T) {
	// Source: https://www.alibabacloud.com/help/en/model-studio/token-plan-team-faq (fetched 2026-11-05), 429 insufficient_quota.
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ledger := &fakeCodeLedger{}
	attempt := qwenAttempt(t, ledger, now, nil)
	attempt.response(t.Context(), 429, http.Header{})
	attempt.observe(t.Context(), attempt.observer.Unary([]byte(`{"error":{"code":"insufficient_quota","message":"Your token-plan quota has been exhausted."}}`)))
	attempt.finish(t.Context())
	if len(ledger.cooldowns) != 1 || !ledger.cooldowns[0].classification.RetryAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("cooldowns = %+v, want one minute fallback without anchor", ledger.cooldowns)
	}
}

func minimaxAttempt(t *testing.T, ledger *fakeCodeLedger, now time.Time, path string) *codeAttempt {
	t.Helper()
	vendor, ok := adapter.Lookup(code.AdapterMiniMaxPlan)
	if !ok {
		t.Fatal("minimax vendor missing")
	}
	endpoint, ok := vendor.Endpoint(path)
	if !ok {
		t.Fatal("minimax endpoint missing")
	}
	server := &Forwarder{now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil)), admitter: ledger, observer: ledger}
	return &codeAttempt{
		attemptSpec: attemptSpec{
			forwarder:   server,
			permit:      sessions.Permit{InitialRecovery: true, Account: code.Account{ID: "account"}, Attempt: code.Attempt{ID: "attempt"}},
			config:      routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.MiniMaxProfile}},
			endpoint:    endpoint,
			model:       "MiniMax-M3",
			publicModel: "MiniMax-M3",
		},
		observer: codeObserver(endpoint, 1),
	}
}

func TestCodeAttemptMiniMaxMessagesUsage429WritesCredentialQuotaCooldown(t *testing.T) {
	// Sources: https://platform.minimax.io/docs/api-reference/errorcode (fetched 2026-11-05), code 2056, and https://platform.minimax.io/docs/api-reference/speech-to-text (fetched 2026-11-05), OaiError envelope.
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ledger := &fakeCodeLedger{}
	attempt := minimaxAttempt(t, ledger, now, "v1/messages")
	attempt.response(t.Context(), 429, http.Header{"Retry-After": {"120"}})
	attempt.observe(t.Context(), attempt.observer.Unary([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"usage limit exceeded (2056)","http_code":"429"},"request_id":"r"}`)))
	attempt.finish(t.Context())
	if len(ledger.cooldowns) != 1 {
		t.Fatalf("cooldowns = %+v, want one credential cooldown", ledger.cooldowns)
	}
	got := ledger.cooldowns[0]
	if got.account != "account" || got.classification.Class != code.CooldownQuota || got.classification.Scope != adapter.ScopeCredential || got.classification.Envelope != "minimax_2056" || !got.classification.RetryAt.Equal(now.Add(120*time.Second)) {
		t.Fatalf("cooldown = %+v", got)
	}
}

func TestCodeAttemptMiniMaxChatAmbiguous2062WritesShortRateCooldownOnly(t *testing.T) {
	// Source: https://platform.minimax.io/docs/api-reference/errorcode (fetched 2026-11-05), code 2062 is ambiguous and never quota.
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ledger := &fakeCodeLedger{}
	attempt := minimaxAttempt(t, ledger, now, "v1/chat/completions")
	attempt.response(t.Context(), 429, http.Header{})
	attempt.observe(t.Context(), attempt.observer.Unary([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"M Plan rate limit reached (2062)","http_code":"429"},"request_id":"r"}`)))
	attempt.finish(t.Context())
	if len(ledger.cooldowns) != 1 {
		t.Fatalf("cooldowns = %+v, want one rate cooldown", ledger.cooldowns)
	}
	got := ledger.cooldowns[0]
	if got.classification.Class != code.CooldownRate || got.classification.Class == code.CooldownQuota || got.classification.Scope != adapter.ScopeCredential || got.classification.Envelope != "minimax_2062" || got.classification.NotExecuted || !got.classification.RetryAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("cooldown = %+v", got)
	}
}

func TestCodeAttemptMiniMaxDeclaredFoldingWritesModelEntitlementCooldown(t *testing.T) {
	// Sources: MiniMax-AI/cli@38aba5f (fetched 2026-11-05), src/errors/api.ts ApiErrorBody and mapApiError folding base_resp.status_code before error.code, and https://platform.minimax.io/docs/api-reference/errorcode (fetched 2026-11-05), codes 2061 and 2056.
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ledger := &fakeCodeLedger{}
	attempt := minimaxAttempt(t, ledger, now, "v1/chat/completions")
	attempt.response(t.Context(), 429, http.Header{})
	attempt.observe(t.Context(), attempt.observer.Unary([]byte(`{"base_resp":{"status_code":2061,"status_msg":"your current token plan not support model"},"error":{"message":"usage limit exceeded","type":"rate_limit_error","code":2056,"http_code":"429"}}`)))
	attempt.finish(t.Context())
	if len(ledger.cooldowns) != 1 {
		t.Fatalf("cooldowns = %+v, want one model cooldown", ledger.cooldowns)
	}
	got := ledger.cooldowns[0]
	if got.account != "account" || got.classification.Class != code.CooldownEntitlement || got.classification.Scope != adapter.ScopeModel || got.classification.Envelope != "minimax_2061" || got.classification.NotExecuted || !got.classification.RetryAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("cooldown = %+v", got)
	}
}

func TestCodeAttemptMiniMaxStandaloneErrorCoolsOnlyTargetModel(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	for _, path := range []string{"v1/chat/completions", "v1/messages"} {
		for _, alias := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/alias=%t", path, alias), func(t *testing.T) {
				ledger := &fakeCodeLedger{}
				attempt := minimaxAttempt(t, ledger, now, path)
				attempt.end.dispatched = true
				if alias {
					attempt.publicModel = "public-model"
				}
				body := `{"base_resp":{"status_code":2061,"status_msg":"your current token plan not support model"}}`
				response := &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
				attempt.response(t.Context(), response.StatusCode, response.Header)
				attempt.deliverNativeResponse(t.Context(), httptest.NewRecorder(), response, "", nil)
				attempt.finish(t.Context())
				if len(ledger.cooldowns) != 1 || ledger.cooldowns[0].model != "MiniMax-M3" || ledger.cooldowns[0].classification.Class != code.CooldownEntitlement || ledger.cooldowns[0].classification.Scope != adapter.ScopeModel || len(ledger.health) != 0 {
					t.Fatalf("cooldowns = %+v, health = %+v", ledger.cooldowns, ledger.health)
				}
				if len(ledger.outcomes) != 1 || ledger.outcomes[0].Origin != "upstream" || ledger.outcomes[0].Kind != "rejected" || len(ledger.settlements) != 1 || ledger.settlements[0].Total != nil || ledger.confirmations != 0 {
					t.Fatalf("outcomes = %+v, settlements = %+v, confirmations = %d", ledger.outcomes, ledger.settlements, ledger.confirmations)
				}
			})
		}
	}
}

func kimiAttempt(t *testing.T, ledger *fakeCodeLedger, now time.Time, path string) *codeAttempt {
	t.Helper()
	vendor, ok := adapter.Lookup(code.AdapterKimiCode)
	if !ok {
		t.Fatal("kimi vendor missing")
	}
	endpoint, ok := vendor.Endpoint(path)
	if !ok {
		t.Fatal("kimi endpoint missing")
	}
	server := &Forwarder{now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil)), admitter: ledger, observer: ledger}
	return &codeAttempt{
		attemptSpec: attemptSpec{
			forwarder:   server,
			permit:      sessions.Permit{InitialRecovery: true, Account: code.Account{ID: "account"}, Attempt: code.Attempt{ID: "attempt"}},
			config:      routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.KimiProfile}},
			endpoint:    endpoint,
			model:       "kimi-model",
			publicModel: "kimi-model",
		},
		observer: codeObserver(endpoint, 1),
	}
}

func TestCodeAttemptKimiQuotaDoesNotRecoverWithoutNonexecutionProof(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	route := code.Route{InitialRecoveryAttempts: 1}
	for name, tc := range map[string]struct {
		path, body, envelope string
	}{
		"structured chat":                    {"v1/chat/completions", `{"error":{"message":"quota exceeded","type":"rate_limit_error","code":"exceeded_current_quota_error"}}`, "kimi_exceeded_current_quota_error"},
		"structured messages":                {"v1/messages", `{"type":"error","error":{"type":"insufficient_quota","message":"quota exceeded"}}`, "kimi_insufficient_quota"},
		"chat envelope on messages endpoint": {"v1/messages", `{"error":{"message":"quota exceeded","type":"rate_limit_error","code":"exceeded_current_quota_error"}}`, ""},
		"messages envelope on chat endpoint": {"v1/chat/completions", `{"type":"error","error":{"type":"insufficient_quota","message":"quota exceeded"}}`, ""},
		"message-only":                       {"v1/chat/completions", `{"error":{"message":"You've reached your 5-hour usage limit. Your quota will reset when the current 5-hour window ends. To continue now, purchase extra usage or upgrade your plan: https://www.kimi.com/membership/subscription?tab=quota","type":"rate_limit_error","code":"rate_limit_exceeded"}}`, ""},
		"extra member":                       {"v1/chat/completions", `{"error":{"message":"quota exceeded","code":"exceeded_current_quota_error","param":null}}`, ""},
	} {
		attempt := kimiAttempt(t, &fakeCodeLedger{}, now, tc.path)
		response := &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}
		recovery, err := attempt.recover(t.Context(), response, route, nil, false)
		if err != nil || recovery != nil {
			t.Fatalf("recover(%s) = %+v, %v, want no replay", name, recovery, err)
		}
	}
}

func TestCodeAttemptMiniMaxUsageAndAmbiguousDoNotRecover(t *testing.T) {
	// Sources: https://platform.minimax.io/docs/api-reference/errorcode (fetched 2026-11-05), codes 2056 and 2062, and https://platform.minimax.io/docs/api-reference/speech-to-text (fetched 2026-11-05), which documents the OaiError envelope only for speech-to-text. It is not proven for chat/messages inference, so replay waits for live envelope qualification and neither shape replays today
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	route := code.Route{InitialRecoveryAttempts: 1}
	proven := minimaxAttempt(t, &fakeCodeLedger{}, now, "v1/chat/completions")
	response := &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"rate_limit_error","message":"usage limit exceeded (2056)","http_code":"429"},"request_id":"r"}`))}
	recovery, err := proven.recover(t.Context(), response, route, nil, false)
	if err != nil || recovery != nil {
		t.Fatalf("recover(proven) = %+v, %v, want no replay pending live envelope qualification", recovery, err)
	}
	ambiguous := minimaxAttempt(t, &fakeCodeLedger{}, now, "v1/chat/completions")
	response = &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"rate_limit_error","message":"M Plan rate limit reached (2062)","http_code":"429"},"request_id":"r"}`))}
	recovery, err = ambiguous.recover(t.Context(), response, route, nil, false)
	if err != nil || recovery != nil {
		t.Fatalf("recover(ambiguous) = %+v, %v, want no replay", recovery, err)
	}
}

type chargeLedger struct {
	charge  json.RawMessage
	attempt string
}

func (l *chargeLedger) ResolvePaidFallback(context.Context, sessions.Admission, authority.Authority) (*code.Operation, error) {
	return nil, nil
}
func (l *chargeLedger) ResolvePaidModel(context.Context, sessions.Admission, authority.Authority) (code.Operation, error) {
	return code.Operation{}, errors.New("unexpected paid model resolution")
}
func (l *chargeLedger) AdmitPaid(context.Context, sessions.PaidAdmission) (sessions.PaidPermit, error) {
	return sessions.PaidPermit{}, errors.New("unexpected paid admission")
}

func (l *chargeLedger) Models(context.Context, code.Route, string) (client.Offers, error) {
	return nil, nil
}
func (l *chargeLedger) ThreadStatus(context.Context, code.Route, string, code.Identity, time.Time) (code.ThreadStatus, error) {
	return code.ThreadStatus{}, nil
}
func (l *chargeLedger) Admit(context.Context, sessions.Admission) (sessions.Permit, error) {
	return sessions.Permit{}, nil
}
func (l *chargeLedger) BindConnection(context.Context, code.Route, string, code.Identity, string, []string) (sessions.Permit, error) {
	return sessions.Permit{}, nil
}
func (l *chargeLedger) MarkDispatched(context.Context, string) error { return nil }
func (l *chargeLedger) ConfirmNonexecution(context.Context, string, int) error {
	return nil
}
func (l *chargeLedger) ObserveCooldown(context.Context, string, time.Time) error { return nil }
func (l *chargeLedger) ObserveCooldownClass(context.Context, string, string, adapter.Classification, time.Time) error {
	return nil
}
func (l *chargeLedger) Settle(context.Context, string, code.Usage) error { return nil }
func (l *chargeLedger) Abort(context.Context, string) error              { return nil }
func (l *chargeLedger) ObserveHealth(context.Context, string, code.HealthObservation) error {
	return nil
}
func (l *chargeLedger) ObserveAllowance(context.Context, string, code.Allowance) error {
	return nil
}
func (l *chargeLedger) ObserveAllowanceCharge(_ context.Context, attempt string, charge json.RawMessage) error {
	l.attempt, l.charge = attempt, charge
	return nil
}
func (l *chargeLedger) ObserveReference(context.Context, string, string) error { return nil }
func (l *chargeLedger) ObserveOutcome(context.Context, string, code.Outcome) error {
	return nil
}
func (l *chargeLedger) RecordRefusal(context.Context, code.Route, string, string, string) error {
	return nil
}

func TestCodeAttemptStoresAllowanceChargeOnlyForOpenCodeGo(t *testing.T) {
	reported := json.RawMessage(`{"billing_source":"go","allowance":0.0021}`)
	for name, tc := range map[string]struct {
		adapter code.Adapter
		paid    bool
		want    bool
	}{
		"opencode go attempt":     {adapter: code.AdapterOpenCodeGo, want: true},
		"other adapter attempt":   {adapter: code.AdapterZAICoding},
		"paid opencode-shaped":    {adapter: code.AdapterOpenCodeGo, paid: true},
		"unknown adapter attempt": {},
	} {
		t.Run(name, func(t *testing.T) {
			ledger := &chargeLedger{}
			attempt := &codeAttempt{attemptSpec: attemptSpec{forwarder: &Forwarder{observer: ledger}, adapter: tc.adapter, permit: sessions.Permit{Attempt: code.Attempt{ID: "attempt-1"}}}}
			observation := code.Observation{Terminal: true, AllowanceCharge: reported}
			if tc.paid {
				paid := &paidAttempt{forwarder: attempt.forwarder, attemptID: attempt.permit.Attempt.ID}
				paid.observe(t.Context(), observation)
			} else {
				attempt.observe(t.Context(), observation)
			}
			if tc.want && (ledger.attempt != "attempt-1" || string(ledger.charge) != string(reported)) {
				t.Fatalf("ledger = %s %s, want the reported charge on attempt-1", ledger.attempt, ledger.charge)
			}
			if !tc.want && ledger.charge != nil {
				t.Fatalf("charge stored = %s, want none", ledger.charge)
			}
		})
	}
}

func TestCodeAttemptLastTerminalChargeWins(t *testing.T) {
	ledger := &chargeLedger{}
	attempt := &codeAttempt{attemptSpec: attemptSpec{forwarder: &Forwarder{observer: ledger}, adapter: code.AdapterOpenCodeGo, permit: sessions.Permit{Attempt: code.Attempt{ID: "attempt-1"}}}}
	attempt.observe(t.Context(), code.Observation{Terminal: true, AllowanceCharge: json.RawMessage(`{"billing_source":"go","allowance":0.001}`)})
	terminal := json.RawMessage(`{"billing_source":"go","allowance":0.0021}`)
	attempt.observe(t.Context(), code.Observation{Terminal: true, AllowanceCharge: terminal})
	if string(ledger.charge) != string(terminal) {
		t.Fatalf("charge = %s, want the last terminal charge %s", ledger.charge, terminal)
	}
}
