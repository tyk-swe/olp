package allowance

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/platform/worker"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	codepacing "github.com/tyk-swe/olp/internal/code/pacing"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/routing"
)

type healthRecord struct {
	accountID   string
	observation code.HealthObservation
}

type cooldownClassRecord struct {
	accountID      string
	model          string
	classification adapter.Classification
	observedAt     time.Time
}

type deactivationRecord struct {
	accountID  string
	reason     string
	observedAt time.Time
}

type fakeStore struct {
	due           []DueAccount
	dueErr        error
	observed      []code.Allowance
	health        []healthRecord
	healthErr     error
	cooldowns     []cooldownClassRecord
	cooldownErr   error
	deactivations []deactivationRecord
	deactivateErr error
	completed     []string
	invalidated   []string
}

func (s *fakeStore) DueAllowanceReads(context.Context, time.Time, int, []string) ([]DueAccount, error) {
	return s.due, s.dueErr
}

func (s *fakeStore) ObserveAllowance(_ context.Context, _ string, allowance code.Allowance) error {
	s.observed = append(s.observed, allowance)
	return nil
}

func (s *fakeStore) ObserveHealth(_ context.Context, accountID string, observation code.HealthObservation) error {
	if s.healthErr != nil {
		return s.healthErr
	}
	s.health = append(s.health, healthRecord{accountID: accountID, observation: observation})
	return nil
}

func (s *fakeStore) ObserveCooldownClass(_ context.Context, accountID, model string, classification adapter.Classification, observedAt time.Time) error {
	if s.cooldownErr != nil {
		return s.cooldownErr
	}
	s.cooldowns = append(s.cooldowns, cooldownClassRecord{
		accountID:      accountID,
		model:          model,
		classification: classification,
		observedAt:     observedAt,
	})
	return nil
}

func (s *fakeStore) DeactivateAccount(_ context.Context, accountID, reason string, observedAt time.Time) error {
	if s.deactivateErr != nil {
		return s.deactivateErr
	}
	s.deactivations = append(s.deactivations, deactivationRecord{
		accountID:  accountID,
		reason:     reason,
		observedAt: observedAt,
	})
	return nil
}

func (s *fakeStore) InvalidateActiveAllowance(_ context.Context, account string) error {
	s.invalidated = append(s.invalidated, account)
	return nil
}

func (s *fakeStore) CompleteAllowanceRead(_ context.Context, account string, _ time.Time) error {
	s.completed = append(s.completed, account)
	return nil
}

type fakeAuthorizer struct {
	err   error
	calls int
}

func (a *fakeAuthorizer) AuthorizeCode(_ context.Context, _ routing.Configuration, account code.Account, _ code.Dispatch) (code.Authorization, error) {
	a.calls++
	if a.err != nil {
		return code.Authorization{}, a.err
	}
	return code.Authorization{
		Principal:       account.Principal,
		CredentialID:    account.CredentialID,
		GrantGeneration: 7,
		Headers: http.Header{
			"Authorization":      {"Bearer token"},
			"Chatgpt-Account-Id": {account.ID},
		},
	}, nil
}

type fakeLocker struct{ held map[string]bool }

func (l fakeLocker) TryLock(_ context.Context, key string, run func() (bool, error)) (bool, bool, error) {
	if l.held[key] {
		return false, false, nil
	}
	progress, err := run()
	return true, progress, err
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func dueAccount() DueAccount {
	return DueAccount{
		Account: code.Account{
			ID: "account-1", ProjectID: "project", ProviderID: "provider", CredentialID: "credential",
			Principal: "principal", Enabled: true,
		},
		Configuration: routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID}},
	}
}

func reader(store *fakeStore, authorizer *fakeAuthorizer, locker fakeLocker, transport http.RoundTripper) *Reader {
	return &Reader{
		Store: store, Authorizer: authorizer, Locker: locker,
		Client: &http.Client{Transport: transport},
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return usageNow },
	}
}

func readFixture(ctx context.Context, r *Reader, entry DueAccount) (worker.Outcome, bool) {
	progress, err := r.read(ctx, entry)
	if err != nil {
		return worker.OutcomeFailure, progress
	}
	return worker.OutcomeSuccess, progress
}

func TestReadWritesActiveAllowanceFromUpstream(t *testing.T) {
	store := &fakeStore{due: []DueAccount{dueAccount()}}
	var seen *http.Request
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(validUsage))}, nil
	})
	outcome, progress := readFixture(t.Context(), reader(store, &fakeAuthorizer{}, fakeLocker{}, transport), store.due[0])
	if outcome != worker.OutcomeSuccess || !progress {
		t.Fatalf("pass = %v, progress %v", outcome, progress)
	}
	if seen == nil || seen.Method != http.MethodGet || seen.URL.String() != UsageURL {
		t.Fatalf("request = %+v", seen)
	}
	if seen.Header.Get("Authorization") != "Bearer token" || seen.Header.Get("Chatgpt-Account-Id") != "account-1" {
		t.Fatalf("credential headers must come from the authorizer, got %v", seen.Header)
	}
	wantUA := code.CodexTUIUserAgentForAccount("principal")
	if ua := seen.Header.Get("User-Agent"); ua != wantUA || seen.Header.Get("Originator") != code.CodexTUIOriginator {
		t.Fatalf("codex allowance probe must set per-account codex-tui User-Agent and Originator, got UA=%q (want %q) Originator=%q (want %q)", ua, wantUA, seen.Header.Get("Originator"), code.CodexTUIOriginator)
	}
	if len(store.observed) != 1 || len(store.completed) != 1 || len(store.health) != 0 {
		t.Fatalf("observed %v completed %v health %v", store.observed, store.completed, store.health)
	}
	for _, w := range store.observed[0].Windows {
		if w.Evidence != code.AllowanceEvidenceActive {
			t.Fatalf("written window evidence = %q", w.Evidence)
		}
	}
}

func TestPassSkipsAccountAnotherWorkerHolds(t *testing.T) {
	store := &fakeStore{due: []DueAccount{dueAccount()}}
	authorizer := &fakeAuthorizer{}
	calls := 0
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(validUsage))}, nil
	})
	outcome, progress := reader(store, authorizer, fakeLocker{held: map[string]bool{"account-1": true}}, transport).Pass(t.Context())
	if outcome != worker.OutcomeSuccess || progress || calls != 0 || authorizer.calls != 0 || len(store.completed) != 0 {
		t.Fatalf("held lock must skip without a read: outcome %v progress %v calls %d completed %v", outcome, progress, calls, store.completed)
	}
}

func TestPassFailureOnlyWhenDueCannotBeRead(t *testing.T) {
	store := &fakeStore{dueErr: errors.New("database down")}
	outcome, progress := reader(store, &fakeAuthorizer{}, fakeLocker{}, nil).Pass(t.Context())
	if outcome != worker.OutcomeFailure || progress {
		t.Fatalf("pass = %v, progress %v", outcome, progress)
	}
}

func TestReadCodexUserAgentFallsBackToAccountIDWhenPrincipalEmpty(t *testing.T) {
	entry := dueAccount()
	entry.Account.Principal = "   "
	store := &fakeStore{due: []DueAccount{entry}}
	var seen *http.Request
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(validUsage))}, nil
	})
	outcome, progress := readFixture(t.Context(), reader(store, &fakeAuthorizer{}, fakeLocker{}, transport), entry)
	if outcome != worker.OutcomeSuccess || !progress {
		t.Fatalf("pass = %v, progress %v", outcome, progress)
	}
	wantUA := code.CodexTUIUserAgentForAccount("account-1")
	if seen == nil || seen.Header.Get("User-Agent") != wantUA || seen.Header.Get("Originator") != code.CodexTUIOriginator {
		t.Fatalf("got UA=%q Originator=%q, want UA=%q Originator=%q", seen.Header.Get("User-Agent"), seen.Header.Get("Originator"), wantUA, code.CodexTUIOriginator)
	}
}

func TestReadClassifiesHTTP401RefusalAndUnavailableHealth(t *testing.T) {
	entry := dueAccount()
	store := &fakeStore{due: []DueAccount{entry}}
	var refusedCred string
	var refusedGen int64
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":"invalid_token"}`))}, nil
	})
	r := reader(store, &fakeAuthorizer{}, fakeLocker{}, transport)
	r.CredentialRefused = func(credentialID string, generation int64) {
		refusedCred = credentialID
		refusedGen = generation
	}
	outcome, progress := readFixture(t.Context(), r, entry)
	if outcome != worker.OutcomeSuccess || progress {
		t.Fatalf("401 outcome = %v, progress %v", outcome, progress)
	}
	if refusedCred != "credential" || refusedGen != 7 {
		t.Fatalf("CredentialRefused = (%q, %d), want (%q, 7)", refusedCred, refusedGen, "credential")
	}
	if len(store.health) != 1 {
		t.Fatalf("health observations = %+v, want 1", store.health)
	}
	got := store.health[0]
	if got.accountID != "account-1" || got.observation.Status != "unavailable" || got.observation.RetryAt == nil || !got.observation.RetryAt.Equal(usageNow.Add(defaultRejectionCooldown)) {
		t.Fatalf("401 health observation = %+v", got)
	}
	if len(store.invalidated) != 1 || len(store.completed) != 1 {
		t.Fatalf("invalidated %v completed %v", store.invalidated, store.completed)
	}
}

func TestReadClassifiesHTTP403RefusalAndCloudflareChallenge(t *testing.T) {
	cases := []struct {
		name           string
		headers        http.Header
		body           string
		wantRefused    bool
		wantDeactivate string
		wantEvictHost  string
		wantCooldown   code.CooldownClass
		wantEnvelope   string
		wantRetry      time.Duration
	}{
		{
			name:           "account deactivated permanently deactivates without refusing credential",
			headers:        http.Header{},
			body:           `{"error":{"code":"account_deactivated","message":"account deactivated"}}`,
			wantRefused:    false,
			wantDeactivate: "codex_account_deactivated",
		},
		{
			name:        "transient forbidden refuses credential and marks unavailable",
			headers:     http.Header{},
			body:        `{"error":{"code":"forbidden","message":"forbidden"}}`,
			wantRefused: true,
			wantRetry:   defaultRejectionCooldown,
		},
		{
			name:          "cloudflare cf-mitigated challenge evicts edge host and cools down without refusing credential",
			headers:       http.Header{"Cf-Mitigated": {"challenge"}, "Retry-After": {"90"}},
			body:          `<html>blocked</html>`,
			wantRefused:   false,
			wantEvictHost: "chatgpt.com",
			wantCooldown:  code.CooldownRate,
			wantEnvelope:  "edge_cloudflare_challenge",
			wantRetry:     90 * time.Second,
		},
		{
			name:          "cloudflare html challenge evicts edge host and cools down without refusing credential",
			headers:       http.Header{},
			body:          `<html><title>Just a moment...</title><script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script>Cloudflare</html>`,
			wantRefused:   false,
			wantEvictHost: "chatgpt.com",
			wantCooldown:  code.CooldownRate,
			wantEnvelope:  "edge_cloudflare_challenge",
			wantRetry:     10 * time.Second,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := dueAccount()
			store := &fakeStore{due: []DueAccount{entry}}
			refused := 0
			var evicted []string
			transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusForbidden, Header: tc.headers.Clone(), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			r := reader(store, &fakeAuthorizer{}, fakeLocker{}, transport)
			r.CredentialRefused = func(string, int64) { refused++ }
			r.onEvictHost = func(scopeKey, host string) {
				evicted = append(evicted, scopeKey+"|"+host)
			}
			outcome, progress := readFixture(t.Context(), r, entry)
			if outcome != worker.OutcomeSuccess || progress {
				t.Fatalf("403 outcome = %v, progress %v", outcome, progress)
			}
			if (refused > 0) != tc.wantRefused {
				t.Fatalf("CredentialRefused calls = %d, wantRefused %v", refused, tc.wantRefused)
			}
			if tc.wantDeactivate != "" {
				if len(store.deactivations) != 1 || store.deactivations[0].accountID != "account-1" || store.deactivations[0].reason != tc.wantDeactivate {
					t.Fatalf("deactivations = %+v, want reason %q", store.deactivations, tc.wantDeactivate)
				}
				if len(store.health) != 0 || len(store.cooldowns) != 0 {
					t.Fatalf("deactivated account must not record fallback health/cooldown: health=%+v cooldowns=%+v", store.health, store.cooldowns)
				}
				return
			}
			if len(store.deactivations) != 0 {
				t.Fatalf("unexpected deactivations = %+v", store.deactivations)
			}
			if tc.wantEvictHost != "" {
				wantEvict := "account:account-1|" + tc.wantEvictHost
				if len(evicted) != 1 || evicted[0] != wantEvict {
					t.Fatalf("evicted = %v, want [%q]", evicted, wantEvict)
				}
			} else if len(evicted) != 0 {
				t.Fatalf("unexpected edge evictions = %v", evicted)
			}
			if tc.wantCooldown != "" {
				if len(store.cooldowns) != 1 {
					t.Fatalf("cooldowns = %+v, want 1", store.cooldowns)
				}
				got := store.cooldowns[0]
				wantRetryAt := usageNow.Add(tc.wantRetry)
				if got.accountID != "account-1" || got.model != "" || got.classification.Class != tc.wantCooldown ||
					got.classification.Scope != adapter.ScopeCredential || got.classification.Envelope != tc.wantEnvelope ||
					!got.classification.RetryAt.Equal(wantRetryAt) {
					t.Fatalf("cooldown = %+v, want class=%s envelope=%s retryAt=%v", got, tc.wantCooldown, tc.wantEnvelope, wantRetryAt)
				}
				return
			}
			if len(store.health) != 1 {
				t.Fatalf("health observations = %+v, want 1", store.health)
			}
			got := store.health[0]
			wantRetryAt := usageNow.Add(tc.wantRetry)
			if got.observation.Status != "unavailable" || got.observation.RetryAt == nil || !got.observation.RetryAt.Equal(wantRetryAt) {
				t.Fatalf("403 health observation = %+v, want unavailable until %v", got, wantRetryAt)
			}
		})
	}
}

func TestReadClassifiesHTTP429WithAndWithoutRetryAfter(t *testing.T) {
	cases := []struct {
		name       string
		retryAfter string
		wantDelay  time.Duration
	}{
		{name: "respects Retry-After seconds", retryAfter: "180", wantDelay: 3 * time.Minute},
		{name: "missing Retry-After uses bounded default", retryAfter: "", wantDelay: defaultRejectionCooldown},
		{name: "zero Retry-After uses bounded default", retryAfter: "0", wantDelay: defaultRejectionCooldown},
		{name: "huge Retry-After is bounded", retryAfter: "99999999", wantDelay: maxRejectionCooldown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := dueAccount()
			store := &fakeStore{due: []DueAccount{entry}}
			refused := 0
			headers := http.Header{}
			if tc.retryAfter != "" {
				headers.Set("Retry-After", tc.retryAfter)
			}
			transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: headers.Clone(), Body: io.NopCloser(strings.NewReader(`{"error":"rate_limited"}`))}, nil
			})
			r := reader(store, &fakeAuthorizer{}, fakeLocker{}, transport)
			r.CredentialRefused = func(string, int64) { refused++ }
			outcome, progress := readFixture(t.Context(), r, entry)
			if outcome != worker.OutcomeSuccess || progress {
				t.Fatalf("429 outcome = %v, progress %v", outcome, progress)
			}
			if refused != 0 {
				t.Fatalf("429 must not refuse credential, got %d calls", refused)
			}
			if len(store.health) != 1 {
				t.Fatalf("health observations = %+v, want 1", store.health)
			}
			got := store.health[0]
			wantRetryAt := usageNow.Add(tc.wantDelay)
			if got.observation.Status != "quota_limited" || got.observation.RetryAt == nil || !got.observation.RetryAt.Equal(wantRetryAt) {
				t.Fatalf("429 health observation = %+v, want quota_limited until %v", got, wantRetryAt)
			}
		})
	}
}

func TestReadMiniMaxActiveAllowanceUnchanged(t *testing.T) {
	entry := DueAccount{
		Account: code.Account{
			ID: "minimax-1", ProjectID: "project", ProviderID: "provider", CredentialID: "credential",
			Principal: "minimax-principal", Enabled: true, Models: []string{"MiniMax-M3"},
		},
		Configuration: routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.MiniMaxProfile}},
	}
	store := &fakeStore{due: []DueAccount{entry}}
	var seen *http.Request
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(minimaxBody(minimaxBucket("MiniMax-M3", ""))))}, nil
	})
	outcome, progress := readFixture(t.Context(), reader(store, &fakeAuthorizer{}, fakeLocker{}, transport), entry)
	if outcome != worker.OutcomeSuccess || !progress {
		t.Fatalf("minimax pass = %v, progress %v", outcome, progress)
	}
	if seen == nil || seen.URL.String() != RemainsURL || seen.Header.Get("User-Agent") != code.ClaudeCLIUserAgent {
		t.Fatalf("minimax request = %+v", seen)
	}
	if len(store.observed) != 1 || len(store.completed) != 1 || len(store.health) != 0 {
		t.Fatalf("minimax observed %v completed %v health %v", store.observed, store.completed, store.health)
	}
}

func TestReadDeactivatesOnHTTP401AccountDeactivated(t *testing.T) {
	entry := dueAccount()
	store := &fakeStore{due: []DueAccount{entry}}
	refused := 0
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusUnauthorized,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"account_deactivated","message":"Your account has been deactivated"}}`)),
		}, nil
	})
	r := reader(store, &fakeAuthorizer{}, fakeLocker{}, transport)
	r.CredentialRefused = func(string, int64) { refused++ }
	outcome, progress := readFixture(t.Context(), r, entry)
	if outcome != worker.OutcomeSuccess || progress {
		t.Fatalf("401 deactivated outcome = %v, progress %v", outcome, progress)
	}
	if refused != 0 {
		t.Fatalf("deactivated 401 must not call CredentialRefused, got %d calls", refused)
	}
	if len(store.deactivations) != 1 || store.deactivations[0].accountID != "account-1" || store.deactivations[0].reason != "codex_account_deactivated" {
		t.Fatalf("deactivations = %+v, want codex_account_deactivated", store.deactivations)
	}
	if len(store.health) != 0 || len(store.cooldowns) != 0 {
		t.Fatalf("deactivated 401 must not record health or cooldown: health=%+v cooldowns=%+v", store.health, store.cooldowns)
	}
}

func TestReadRegionBlockEvictsEdgeHostWithoutRefusingCredential(t *testing.T) {
	entry := dueAccount()
	store := &fakeStore{due: []DueAccount{entry}}
	refused := 0
	var evicted []string
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusUnavailableForLegalReasons,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"User location is not supported"}}`)),
		}, nil
	})
	r := reader(store, &fakeAuthorizer{}, fakeLocker{}, transport)
	r.CredentialRefused = func(string, int64) { refused++ }
	r.onEvictHost = func(scopeKey, host string) {
		evicted = append(evicted, scopeKey+"|"+host)
	}
	outcome, progress := readFixture(t.Context(), r, entry)
	if outcome != worker.OutcomeSuccess || progress {
		t.Fatalf("region block outcome = %v, progress %v", outcome, progress)
	}
	if refused != 0 {
		t.Fatalf("region block must not call CredentialRefused, got %d", refused)
	}
	if len(evicted) != 1 || evicted[0] != "account:account-1|chatgpt.com" {
		t.Fatalf("evicted = %v, want [account:account-1|chatgpt.com]", evicted)
	}
	if len(store.cooldowns) != 1 || store.cooldowns[0].classification.Class != code.CooldownCapacity || store.cooldowns[0].classification.Envelope != "edge_region_blocked" {
		t.Fatalf("cooldowns = %+v, want edge_region_blocked capacity cooldown", store.cooldowns)
	}
}

func TestReadCodexCooldownEscalationAndSuccessReset(t *testing.T) {
	pacer := codepacing.NewCodexPacer()
	now := usageNow
	entry := dueAccount()
	store := &fakeStore{due: []DueAccount{entry}}

	status := http.StatusForbidden
	body := `<html><title>Just a moment...</title><script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script>Cloudflare</html>`
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	r := reader(store, &fakeAuthorizer{}, fakeLocker{}, transport)
	r.CodexPacer = pacer
	r.Now = func() time.Time { return now }
	r.sleep = func(context.Context, time.Duration) error { return nil }

	// First Cloudflare challenge: 10s unescalated cooldown.
	if outcome, _ := readFixture(t.Context(), r, entry); outcome != worker.OutcomeSuccess {
		t.Fatalf("first challenge outcome = %v", outcome)
	}
	// Second Cloudflare challenge within decay TTL: escalated to 20s.
	now = now.Add(time.Second)
	if outcome, _ := readFixture(t.Context(), r, entry); outcome != worker.OutcomeSuccess {
		t.Fatalf("second challenge outcome = %v", outcome)
	}
	// Third Cloudflare challenge: escalated to 40s.
	now = now.Add(time.Second)
	if outcome, _ := readFixture(t.Context(), r, entry); outcome != worker.OutcomeSuccess {
		t.Fatalf("third challenge outcome = %v", outcome)
	}
	if len(store.cooldowns) != 3 {
		t.Fatalf("cooldowns count = %d, want 3", len(store.cooldowns))
	}
	wantDelays := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second}
	for i, want := range wantDelays {
		got := store.cooldowns[i].classification.RetryAt.Sub(store.cooldowns[i].observedAt)
		if got != want {
			t.Fatalf("challenge[%d] cooldown = %v, want %v", i, got, want)
		}
	}

	// Successful read resets failure streak in the shared pacer.
	now = now.Add(time.Second)
	status = http.StatusOK
	body = validUsage
	if outcome, progress := readFixture(t.Context(), r, entry); outcome != worker.OutcomeSuccess || !progress {
		t.Fatalf("success read = (%v, %v), want (success, true)", outcome, progress)
	}

	// Next Cloudflare challenge after success starts unescalated at 10s again.
	now = now.Add(time.Second)
	status = http.StatusForbidden
	body = `<html><title>Just a moment...</title><script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script>Cloudflare</html>`
	if outcome, _ := readFixture(t.Context(), r, entry); outcome != worker.OutcomeSuccess {
		t.Fatalf("post-reset challenge outcome = %v", outcome)
	}
	if got := store.cooldowns[3].classification.RetryAt.Sub(store.cooldowns[3].observedAt); got != 10*time.Second {
		t.Fatalf("post-reset cooldown = %v, want 10s", got)
	}
}

func TestReadCodexPacerCoordinationAndContextCancellation(t *testing.T) {
	pacer := codepacing.NewCodexPacer()
	// Simulate an inference request just dispatched on the same account.
	pacer.ReserveDelay("account-1", usageNow)

	entry := dueAccount()
	store := &fakeStore{due: []DueAccount{entry}}
	var sleeps []time.Duration
	requests := 0
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(validUsage))}, nil
	})
	r := reader(store, &fakeAuthorizer{}, fakeLocker{}, transport)
	r.CodexPacer = pacer
	r.sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}

	outcome, progress := readFixture(t.Context(), r, entry)
	if outcome != worker.OutcomeSuccess || !progress {
		t.Fatalf("paced read = (%v, %v), want (success, true)", outcome, progress)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}
	if len(sleeps) != 1 || sleeps[0] < codepacing.CodexBaseGap || sleeps[0] >= codepacing.CodexBaseGap+codepacing.CodexJitterSpan {
		t.Fatalf("pacing sleeps = %v, want 1 delay in [%v, %v)", sleeps, codepacing.CodexBaseGap, codepacing.CodexBaseGap+codepacing.CodexJitterSpan)
	}

	// Unclassified HTTP 429 records throttle in shared pacer so subsequent inference waits past retryAt.
	throttleTransport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Retry-After": {"120"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":"rate_limited"}`)),
		}, nil
	})
	rThrottle := reader(&fakeStore{due: []DueAccount{entry}}, &fakeAuthorizer{}, fakeLocker{}, throttleTransport)
	rThrottle.CodexPacer = pacer
	rThrottle.sleep = func(context.Context, time.Duration) error { return nil }
	if outcome, _ := readFixture(t.Context(), rThrottle, entry); outcome != worker.OutcomeSuccess {
		t.Fatalf("throttled read outcome = %v", outcome)
	}
	if nextDelay := pacer.ReserveDelay("account-1", usageNow.Add(time.Second)); nextDelay < 119*time.Second {
		t.Fatalf("pacer delay after allowance 429 = %v, want >= 119s", nextDelay)
	}

	// Context cancellation during pacing wait aborts immediately without calling upstream.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	canceledRequests := 0
	rCancel := reader(&fakeStore{due: []DueAccount{entry}}, &fakeAuthorizer{}, fakeLocker{}, roundTripFunc(func(*http.Request) (*http.Response, error) {
		canceledRequests++
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(validUsage))}, nil
	}))
	rCancel.CodexPacer = pacer
	outcome, progress = readFixture(ctx, rCancel, entry)
	if outcome != worker.OutcomeFailure || progress || canceledRequests != 0 {
		t.Fatalf("canceled paced read = (%v, %v, reqs=%d), want (failure, false, 0)", outcome, progress, canceledRequests)
	}
}

func TestPassAppliesBoundedInterAccountJitterAndHonorsCancel(t *testing.T) {
	acct1 := dueAccount()
	acct2 := dueAccount()
	acct2.Account.ID = "account-2"
	acct3 := dueAccount()
	acct3.Account.ID = "account-3"
	store := &fakeStore{due: []DueAccount{acct1, acct2, acct3}}

	var sleeps []time.Duration
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(validUsage))}, nil
	})
	r := reader(store, &fakeAuthorizer{}, fakeLocker{}, transport)
	r.qualified = func(routing.Configuration) bool { return true }
	r.sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}

	outcome, progress := r.Pass(t.Context())
	if outcome != worker.OutcomeSuccess || !progress {
		t.Fatalf("multi-account pass = (%v, %v), want (success, true)", outcome, progress)
	}
	if len(store.completed) != 3 {
		t.Fatalf("completed = %v, want 3 accounts", store.completed)
	}
	if len(sleeps) != 2 {
		t.Fatalf("inter-account sleeps = %v, want 2 sleeps for 3 accounts", sleeps)
	}
	for i, d := range sleeps {
		if d < interAccountJitterMin || d >= interAccountJitterMax {
			t.Fatalf("inter-account sleep[%d] = %v, want in [%v, %v)", i, d, interAccountJitterMin, interAccountJitterMax)
		}
	}

	// Cancel during inter-account sleep stops the pass before reading remaining accounts.
	cancelStore := &fakeStore{due: []DueAccount{acct1, acct2, acct3}}
	rCancel := reader(cancelStore, &fakeAuthorizer{}, fakeLocker{}, transport)
	rCancel.qualified = func(routing.Configuration) bool { return true }
	ctx, cancel := context.WithCancel(t.Context())
	rCancel.sleep = func(sctx context.Context, _ time.Duration) error {
		cancel()
		return sctx.Err()
	}
	outcome, progress = rCancel.Pass(ctx)
	if outcome != worker.OutcomeFailure || !progress {
		t.Fatalf("canceled multi-account pass = (%v, %v), want (failure, true)", outcome, progress)
	}
	if len(cancelStore.completed) != 1 {
		t.Fatalf("completed after cancel = %v, want only 1 account", cancelStore.completed)
	}
}
