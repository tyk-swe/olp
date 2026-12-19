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
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/routing"
)

type fakeStore struct {
	due         []DueAccount
	dueErr      error
	observed    []code.Allowance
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

func (a *fakeAuthorizer) AuthorizeCode(context.Context, routing.Configuration, code.Account, code.Dispatch) (code.Authorization, error) {
	a.calls++
	if a.err != nil {
		return code.Authorization{}, a.err
	}
	return code.Authorization{Principal: "principal", Headers: http.Header{
		"Authorization":      {"Bearer token"},
		"Chatgpt-Account-Id": {"account-1"},
	}}, nil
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
	if ua := seen.Header.Get("User-Agent"); ua != code.CodexCLIUserAgent || seen.Header.Get("Originator") != code.CodexOriginator {
		t.Fatalf("codex allowance probe must set authentic User-Agent and Originator, got UA=%q Originator=%q", ua, seen.Header.Get("Originator"))
	}
	if len(store.observed) != 1 || len(store.completed) != 1 {
		t.Fatalf("observed %v completed %v", store.observed, store.completed)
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
