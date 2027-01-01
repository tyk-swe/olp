package allowance

import (
	"context"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/worker"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/routing"
)

type healthRecord struct {
	accountID   string
	observation code.HealthObservation
}

type fakeStore struct {
	due         []DueAccount
	dueErr      error
	observed    []code.Allowance
	health      []healthRecord
	healthErr   error
	completed   []string
	invalidated []string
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
		name        string
		headers     http.Header
		body        string
		wantRefused bool
		wantRetry   time.Duration
	}{
		{
			name:        "credential forbidden refuses credential and marks unavailable",
			headers:     http.Header{},
			body:        `{"error":{"code":"account_deactivated","message":"account deactivated"}}`,
			wantRefused: true,
			wantRetry:   defaultRejectionCooldown,
		},
		{
			name:        "cloudflare cf-mitigated challenge cools down without refusing credential",
			headers:     http.Header{"Cf-Mitigated": {"challenge"}, "Retry-After": {"90"}},
			body:        `<html>blocked</html>`,
			wantRefused: false,
			wantRetry:   90 * time.Second,
		},
		{
			name:        "cloudflare html challenge cools down without refusing credential",
			headers:     http.Header{},
			body:        `<html><title>Just a moment...</title><script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script>Cloudflare</html>`,
			wantRefused: false,
			wantRetry:   defaultRejectionCooldown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := dueAccount()
			store := &fakeStore{due: []DueAccount{entry}}
			refused := 0
			transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusForbidden, Header: tc.headers.Clone(), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			r := reader(store, &fakeAuthorizer{}, fakeLocker{}, transport)
			r.CredentialRefused = func(string, int64) { refused++ }
			outcome, progress := readFixture(t.Context(), r, entry)
			if outcome != worker.OutcomeSuccess || progress {
				t.Fatalf("403 outcome = %v, progress %v", outcome, progress)
			}
			if (refused > 0) != tc.wantRefused {
				t.Fatalf("CredentialRefused calls = %d, wantRefused %v", refused, tc.wantRefused)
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

func TestCodexAllowanceUsesChromeHTTP1Fingerprint(t *testing.T) {
	fp, ok := allowanceFingerprintConfig(codex.ProfileID)
	if !ok {
		t.Fatalf("expected fingerprint config for %q", codex.ProfileID)
	}
	if fp.Profile != egress.ProfileChromeHTTP1 {
		t.Fatalf("Profile = %q, want %q", fp.Profile, egress.ProfileChromeHTTP1)
	}
	if fp.HeaderOrder == nil || fp.HeaderOrderKey == "" {
		t.Fatalf("expected non-nil HeaderOrder and non-empty HeaderOrderKey, got %+v", fp)
	}
	if _, ok := allowanceFingerprintConfig(plans.MiniMaxProfile); ok {
		t.Fatalf("unexpected fingerprint config for %q", plans.MiniMaxProfile)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	rootsPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	entry := dueAccount()
	entry.Configuration.Options.Network = &egress.ConnectionOptions{TrustRootsPEM: rootsPEM}
	r := &Reader{
		Egress: &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}},
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	client, cleanup, err := r.httpClient(t.Context(), entry)
	if err != nil {
		t.Fatalf("httpClient: %v", err)
	}
	defer cleanup()

	resp, err := client.Get(srv.URL + "/backend-api/wham/usage")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got := resp.Header.Get("X-Proto"); got != "HTTP/1.1" {
		t.Fatalf("codex allowance negotiated %q against HTTP/2 server, want HTTP/1.1", got)
	}
}
