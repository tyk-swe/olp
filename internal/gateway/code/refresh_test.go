package code

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/sessions"
	providerconfig "github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/routing"
)

type stubAuthorizer struct {
	fn func(context.Context, routing.Configuration, code.Account, code.Dispatch) (code.Authorization, error)
}

func (s *stubAuthorizer) AuthorizeCode(ctx context.Context, cfg routing.Configuration, account code.Account, dispatch code.Dispatch) (code.Authorization, error) {
	return s.fn(ctx, cfg, account, dispatch)
}

func validCodexAuth(credentialID string, generation int64, principal string) code.Authorization {
	return code.Authorization{
		CredentialID:    credentialID,
		GrantGeneration: generation,
		Principal:       principal,
		Headers: http.Header{
			"Authorization":      {"Bearer fresh-token"},
			"Chatgpt-Account-Id": {"acct-123"},
		},
	}
}

func refreshTestAttempt(t testing.TB, forwarder *Forwarder, credentialID string, generation int64, principal string) (*codeAttempt, adapter.Vendor) {
	t.Helper()
	vendor, ok := adapter.Lookup(code.AdapterCodex)
	if !ok {
		t.Fatal("codex vendor missing")
	}
	endpoint, ok := vendor.Endpoint("responses")
	if !ok {
		t.Fatal("codex responses endpoint missing")
	}
	attempt := &codeAttempt{
		attemptSpec: attemptSpec{
			forwarder: forwarder,
			permit: sessions.Permit{
				InitialRecovery: true,
				Account:         code.Account{ID: "account-1", CredentialID: credentialID, Principal: principal},
				Attempt:         code.Attempt{ID: "attempt-1"},
				Pin:             code.Pin{Principal: principal},
			},
			config:      routing.Configuration{Identity: providerconfig.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID}},
			auth:        validCodexAuth(credentialID, generation, principal),
			endpoint:    endpoint,
			model:       "gpt-model",
			publicModel: "public-model",
		},
		observer: codeObserver(endpoint, 1),
	}
	return attempt, vendor
}

func TestCredentialRefreshCoalescesConcurrentWaiters(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const waiters = 50
		const credID = "cred-shared"
		const principal = "principal-1"

		var (
			inFlight    atomic.Int32
			maxInFlight atomic.Int32
			totalCalls  atomic.Int32
			generation  atomic.Int64
		)
		generation.Store(1)

		firstProbeEntered := make(chan struct{})
		releaseFirstProbe := make(chan struct{})
		var firstOnce sync.Once

		auth := &stubAuthorizer{
			fn: func(ctx context.Context, _ routing.Configuration, _ code.Account, _ code.Dispatch) (code.Authorization, error) {
				cur := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				call := totalCalls.Add(1)
				if call == 1 {
					firstOnce.Do(func() { close(firstProbeEntered) })
					select {
					case <-releaseFirstProbe:
					case <-ctx.Done():
						return code.Authorization{}, ctx.Err()
					}
				}
				return validCodexAuth(credID, generation.Load(), principal), nil
			},
		}

		forwarder := &Forwarder{
			authorizer: auth,
			log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		}

		results := make([]bool, waiters)
		var wg sync.WaitGroup
		for i := range waiters {
			attempt, vendor := refreshTestAttempt(t, forwarder, credID, 1, principal)
			wg.Go(func() {
				results[i] = attempt.refreshed(t.Context(), vendor)
			})
		}

		// Wait until the first probe is active and all 50 waiters are blocked on the shared flight.
		<-firstProbeEntered
		synctest.Wait()

		if got := totalCalls.Load(); got != 1 {
			t.Fatalf("total AuthorizeCode calls while 50 waiters blocked = %d, want 1", got)
		}

		// Release the first probe (still generation 1), let poller enter backoff, then advance to generation 2.
		close(releaseFirstProbe)
		synctest.Wait()

		generation.Store(2)
		wg.Wait()

		for i, ok := range results {
			if !ok {
				t.Fatalf("waiter %d returned false, want true", i)
			}
		}
		if got := maxInFlight.Load(); got != 1 {
			t.Fatalf("max concurrent AuthorizeCode calls = %d, want 1", got)
		}
		if got := totalCalls.Load(); got > 2 {
			t.Fatalf("total AuthorizeCode calls = %d, want <= 2", got)
		}
	})
}

func TestCredentialRefreshValidatesPerWaiterPrincipal(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const credID = "cred-validate"

		probeEntered := make(chan struct{})
		releaseProbe := make(chan struct{})
		var once sync.Once

		auth := &stubAuthorizer{
			fn: func(ctx context.Context, _ routing.Configuration, _ code.Account, _ code.Dispatch) (code.Authorization, error) {
				once.Do(func() { close(probeEntered) })
				select {
				case <-releaseProbe:
				case <-ctx.Done():
					return code.Authorization{}, ctx.Err()
				}
				return validCodexAuth(credID, 2, "principal-a"), nil
			},
		}

		forwarder := &Forwarder{authorizer: auth}
		validAttempt, vendor := refreshTestAttempt(t, forwarder, credID, 1, "principal-a")
		mismatchAttempt, _ := refreshTestAttempt(t, forwarder, credID, 1, "principal-b")

		var validOK, mismatchOK bool
		var wg sync.WaitGroup
		wg.Go(func() { validOK = validAttempt.refreshed(t.Context(), vendor) })
		wg.Go(func() { mismatchOK = mismatchAttempt.refreshed(t.Context(), vendor) })

		<-probeEntered
		synctest.Wait()
		close(releaseProbe)
		wg.Wait()

		if !validOK {
			t.Fatal("valid waiter returned false, want true")
		}
		if mismatchOK {
			t.Fatal("principal-mismatched waiter returned true, want false")
		}
	})
}

func TestCredentialRefreshBackoffCapsQueriesOverTimeout(t *testing.T) {
	t.Parallel()

	for _, waiters := range []int{1, 50} {
		t.Run("waiters="+string(rune('0'+waiters/10))+string(rune('0'+waiters%10)), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const credID = "cred-timeout"
				const principal = "principal-timeout"

				var totalCalls atomic.Int32
				auth := &stubAuthorizer{
					fn: func(_ context.Context, _ routing.Configuration, _ code.Account, _ code.Dispatch) (code.Authorization, error) {
						totalCalls.Add(1)
						// Generation never advances.
						return validCodexAuth(credID, 1, principal), nil
					},
				}

				forwarder := &Forwarder{authorizer: auth}
				results := make([]bool, waiters)
				var wg sync.WaitGroup
				for i := range waiters {
					attempt, vendor := refreshTestAttempt(t, forwarder, credID, 1, principal)
					wg.Go(func() {
						results[i] = attempt.refreshed(t.Context(), vendor)
					})
				}

				wg.Wait()

				for i, ok := range results {
					if ok {
						t.Fatalf("waiter %d returned true on timeout, want false", i)
					}
				}
				calls := totalCalls.Load()
				if calls < 1 || calls > 10 {
					t.Fatalf("AuthorizeCode calls over 10s timeout with %d waiters = %d, want in [1, 10]", waiters, calls)
				}
			})
		})
	}
}

func TestCredentialRefreshCancellationIsolationAndCleanup(t *testing.T) {
	t.Parallel()

	t.Run("canceling one waiter does not cancel siblings", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const credID = "cred-cancel-one"
			const principal = "principal-1"

			var generation atomic.Int64
			generation.Store(1)

			firstProbeEntered := make(chan struct{})
			releaseFirstProbe := make(chan struct{})
			var once sync.Once

			auth := &stubAuthorizer{
				fn: func(ctx context.Context, _ routing.Configuration, _ code.Account, _ code.Dispatch) (code.Authorization, error) {
					once.Do(func() { close(firstProbeEntered) })
					select {
					case <-releaseFirstProbe:
					case <-ctx.Done():
						return code.Authorization{}, ctx.Err()
					}
					return validCodexAuth(credID, generation.Load(), principal), nil
				},
			}

			forwarder := &Forwarder{authorizer: auth}
			ctx1, cancel1 := context.WithCancel(t.Context())
			defer cancel1()

			attempt1, vendor := refreshTestAttempt(t, forwarder, credID, 1, principal)
			attempt2, _ := refreshTestAttempt(t, forwarder, credID, 1, principal)

			done1 := make(chan bool, 1)
			done2 := make(chan bool, 1)
			go func() { done1 <- attempt1.refreshed(ctx1, vendor) }()
			go func() { done2 <- attempt2.refreshed(t.Context(), vendor) }()

			<-firstProbeEntered
			synctest.Wait()

			// Cancel waiter 1; it should exit promptly while waiter 2 continues.
			cancel1()
			if ok := <-done1; ok {
				t.Fatal("canceled waiter returned true, want false")
			}

			generation.Store(2)
			close(releaseFirstProbe)

			if ok := <-done2; !ok {
				t.Fatal("sibling waiter returned false after waiter 1 canceled, want true")
			}
		})
	})

	t.Run("canceling all waiters stops background poller promptly", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const credID = "cred-cancel-all"
			const principal = "principal-1"

			probeEntered := make(chan struct{})
			pollCanceled := make(chan struct{})
			var calls atomic.Int32

			auth := &stubAuthorizer{
				fn: func(ctx context.Context, _ routing.Configuration, _ code.Account, _ code.Dispatch) (code.Authorization, error) {
					if calls.Add(1) == 1 {
						close(probeEntered)
						<-ctx.Done()
						close(pollCanceled)
						return code.Authorization{}, ctx.Err()
					}
					return validCodexAuth(credID, 2, principal), nil
				},
			}

			forwarder := &Forwarder{authorizer: auth}
			ctx1, cancel1 := context.WithCancel(t.Context())
			ctx2, cancel2 := context.WithCancel(t.Context())

			attempt1, vendor := refreshTestAttempt(t, forwarder, credID, 1, principal)
			attempt2, _ := refreshTestAttempt(t, forwarder, credID, 1, principal)

			var wg sync.WaitGroup
			wg.Go(func() {
				if attempt1.refreshed(ctx1, vendor) {
					t.Error("canceled waiter 1 returned true")
				}
			})
			wg.Go(func() {
				if attempt2.refreshed(ctx2, vendor) {
					t.Error("canceled waiter 2 returned true")
				}
			})

			<-probeEntered
			synctest.Wait()

			cancel1()
			synctest.Wait()
			select {
			case <-pollCanceled:
				t.Fatal("poller stopped while sibling waiter was still active")
			default:
			}

			cancel2()
			<-pollCanceled
			wg.Wait()

			// Subsequent waiter on the same key starts a fresh poller and succeeds.
			attempt3, _ := refreshTestAttempt(t, forwarder, credID, 1, principal)
			if !attempt3.refreshed(t.Context(), vendor) {
				t.Fatal("fresh waiter after previous cancellation returned false, want true")
			}
		})
	})
}

func TestCredentialRefreshDifferentKeysIndependent(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		blockA := make(chan struct{})
		enteredA := make(chan struct{})
		var onceA sync.Once

		auth := &stubAuthorizer{
			fn: func(ctx context.Context, _ routing.Configuration, account code.Account, _ code.Dispatch) (code.Authorization, error) {
				if account.CredentialID == "cred-a" {
					onceA.Do(func() { close(enteredA) })
					select {
					case <-blockA:
					case <-ctx.Done():
						return code.Authorization{}, ctx.Err()
					}
					return validCodexAuth("cred-a", 2, account.Principal), nil
				}
				return validCodexAuth("cred-b", 2, account.Principal), nil
			},
		}

		forwarder := &Forwarder{authorizer: auth}
		attemptA, vendor := refreshTestAttempt(t, forwarder, "cred-a", 1, "principal-a")
		attemptB, _ := refreshTestAttempt(t, forwarder, "cred-b", 1, "principal-b")

		doneA := make(chan bool, 1)
		go func() { doneA <- attemptA.refreshed(t.Context(), vendor) }()
		<-enteredA

		// cred-b must complete immediately without waiting for cred-a.
		if !attemptB.refreshed(t.Context(), vendor) {
			t.Fatal("cred-b waiter returned false, want true")
		}

		close(blockA)
		if !<-doneA {
			t.Fatal("cred-a waiter returned false, want true")
		}
	})
}

func TestCredentialRefreshAuthorizesEachEndpoint(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const credID = "cred-kimi"
		const principal = "principal-kimi"

		vendor, ok := adapter.Lookup(code.AdapterKimiCode)
		if !ok {
			t.Fatal("kimi vendor missing")
		}
		release := make(chan struct{})
		auth := &stubAuthorizer{
			fn: func(_ context.Context, _ routing.Configuration, _ code.Account, dispatch code.Dispatch) (code.Authorization, error) {
				<-release
				endpoint, _ := vendor.Endpoint(dispatch.ClientPath)
				return code.Authorization{
					CredentialID: credID, GrantGeneration: 2, Principal: principal,
					Headers: http.Header{endpoint.CredentialHeader: {"fresh-key"}},
				}, nil
			},
		}
		forwarder := &Forwarder{authorizer: auth}

		var wg sync.WaitGroup
		for _, path := range []string{"v1/messages", "v1/chat/completions"} {
			attempt, _ := refreshTestAttempt(t, forwarder, credID, 1, principal)
			if attempt.endpoint, ok = vendor.Endpoint(path); !ok {
				t.Fatalf("kimi %s endpoint missing", path)
			}
			wg.Go(func() {
				if !attempt.refreshed(t.Context(), vendor) {
					t.Errorf("%s waiter returned false, want true", path)
				}
			})
		}
		synctest.Wait()
		close(release)
		wg.Wait()
	})
}

func TestCredentialRefreshAbandonsStalledProbe(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const credID = "cred-stalled"
		const principal = "principal-1"

		var calls atomic.Int32
		forwarder := &Forwarder{authorizer: &stubAuthorizer{
			fn: func(ctx context.Context, _ routing.Configuration, _ code.Account, _ code.Dispatch) (code.Authorization, error) {
				if calls.Add(1) == 1 {
					<-ctx.Done()
					return code.Authorization{}, ctx.Err()
				}
				return validCodexAuth(credID, 2, principal), nil
			},
		}}
		first, vendor := refreshTestAttempt(t, forwarder, credID, 1, principal)
		second, _ := refreshTestAttempt(t, forwarder, credID, 1, principal)

		var wg sync.WaitGroup
		wg.Go(func() { first.refreshed(t.Context(), vendor) })
		time.Sleep(refreshWaitTimeout / 2)
		// The second waiter joins the stalled flight and keeps it alive after
		// the first one times out.
		if !second.refreshed(t.Context(), vendor) {
			t.Error("waiter behind a stalled probe returned false, want true")
		}
		wg.Wait()
	})
}

func TestRecoverCredentialRefreshAndFallback(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	t.Run("refresh succeeds preserves Recovery fields", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ledger := &fakeCodeLedger{}
			forwarder := &Forwarder{
				now:    func() time.Time { return now },
				log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
				ledger: ledger,
				authorizer: &stubAuthorizer{
					fn: func(_ context.Context, _ routing.Configuration, _ code.Account, _ code.Dispatch) (code.Authorization, error) {
						return validCodexAuth("cred-1", 2, "principal-1"), nil
					},
				},
			}
			attempt, _ := refreshTestAttempt(t, forwarder, "cred-1", 1, "principal-1")
			attempt.end.dispatched = true
			resp := &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"token_expired","code":"token_expired"}}`)),
			}
			attempt.response(t.Context(), resp.StatusCode, resp.Header)

			rec, err := attempt.recover(t.Context(), resp, code.Route{InitialRecoveryAttempts: 1}, nil, false)
			if err != nil {
				t.Fatalf("recover error = %v, want nil", err)
			}
			if rec == nil || rec.AccountID != "account-1" || rec.CredentialID != "cred-1" || rec.GrantGeneration != 1 || rec.Envelope != "codex_token_expired" {
				t.Fatalf("recovery = %+v, want same-account refresh recovery", rec)
			}
			if ledger.confirmations != 1 {
				t.Fatalf("confirmations = %d, want 1", ledger.confirmations)
			}
		})
	})

	t.Run("refresh timeout falls back to another account", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ledger := &fakeCodeLedger{}
			forwarder := &Forwarder{
				now:    func() time.Time { return now },
				log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
				ledger: ledger,
				authorizer: &stubAuthorizer{
					fn: func(_ context.Context, _ routing.Configuration, _ code.Account, _ code.Dispatch) (code.Authorization, error) {
						return validCodexAuth("cred-1", 1, "principal-1"), nil
					},
				},
			}
			attempt, _ := refreshTestAttempt(t, forwarder, "cred-1", 1, "principal-1")
			attempt.end.dispatched = true
			resp := &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"token_expired","code":"token_expired"}}`)),
			}
			attempt.response(t.Context(), resp.StatusCode, resp.Header)

			rec, err := attempt.recover(t.Context(), resp, code.Route{InitialRecoveryAttempts: 1}, nil, false)
			if err != nil {
				t.Fatalf("recover error = %v, want nil", err)
			}
			if rec == nil || rec.AccountID != "" || rec.CredentialID != "" || rec.GrantGeneration != 0 || rec.Envelope != "codex_token_expired" {
				t.Fatalf("recovery = %+v, want failover recovery without pinned account", rec)
			}
		})
	})

	t.Run("unsafe recovery refuses without polling", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		ledger := &fakeCodeLedger{}
		forwarder := &Forwarder{
			now:    func() time.Time { return now },
			log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			ledger: ledger,
			authorizer: &stubAuthorizer{
				fn: func(_ context.Context, _ routing.Configuration, _ code.Account, _ code.Dispatch) (code.Authorization, error) {
					calls.Add(1)
					return validCodexAuth("cred-1", 2, "principal-1"), nil
				},
			},
		}
		attempt, _ := refreshTestAttempt(t, forwarder, "cred-1", 1, "principal-1")
		attempt.permit.InitialRecovery = false
		attempt.end.dispatched = true
		resp := &http.Response{
			StatusCode: http.StatusUnauthorized,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"token_expired","code":"token_expired"}}`)),
		}
		attempt.response(t.Context(), resp.StatusCode, resp.Header)

		rec, err := attempt.recover(t.Context(), resp, code.Route{InitialRecoveryAttempts: 1}, nil, false)
		if rec != nil {
			t.Fatalf("recovery = %+v, want nil", rec)
		}
		var refusal *code.Refusal
		if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "code_recovery_unsafe" {
			t.Fatalf("err = %v, want 409 code_recovery_unsafe", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("AuthorizeCode calls = %d, want 0", calls.Load())
		}
	})
}

func baselineRefreshed(ctx context.Context, a *codeAttempt, vendor adapter.Vendor) bool {
	refreshCtx, cancel := context.WithTimeout(ctx, refreshWaitTimeout)
	defer cancel()
	ticker := time.NewTicker(refreshInitialBackoff)
	defer ticker.Stop()
	for {
		auth, err := a.forwarder.authorizer.AuthorizeCode(refreshCtx, a.config, a.permit.Account, code.Dispatch{Adapter: vendor.Adapter, Protocol: a.endpoint.Protocol, ClientPath: a.endpoint.ClientPath})
		if err == nil && auth.CredentialID == a.auth.CredentialID && auth.GrantGeneration > a.auth.GrantGeneration && vendor.ValidateAuthorization(a.endpoint, auth, a.permit.Pin.Principal) == nil {
			return true
		}
		select {
		case <-refreshCtx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func BenchmarkCredentialRefreshWaiters(b *testing.B) {
	const waiters = 50
	const credID = "cred-bench"
	const principal = "principal-bench"
	const refreshAfter = 450 * time.Millisecond

	run := func(b *testing.B, waitFn func(context.Context, *codeAttempt, adapter.Vendor) bool) {
		var totalCalls atomic.Int64
		allWakeups := make([]time.Duration, 0, b.N*waiters)

		for range b.N {
			var (
				generation atomic.Int64
				refreshed  atomic.Int64
			)
			generation.Store(1)

			auth := &stubAuthorizer{
				fn: func(_ context.Context, _ routing.Configuration, _ code.Account, _ code.Dispatch) (code.Authorization, error) {
					totalCalls.Add(1)
					return validCodexAuth(credID, generation.Load(), principal), nil
				},
			}
			forwarder := &Forwarder{authorizer: auth}

			wakeups := make([]time.Duration, waiters)
			var wg sync.WaitGroup
			timer := time.AfterFunc(refreshAfter, func() {
				refreshed.Store(time.Now().UnixNano())
				generation.Store(2)
			})
			for i := range waiters {
				attempt, vendor := refreshTestAttempt(b, forwarder, credID, 1, principal)
				wg.Go(func() {
					ok := waitFn(b.Context(), attempt, vendor)
					if !ok {
						b.Error("waiter did not observe refresh")
						return
					}
					if ts := refreshed.Load(); ts > 0 {
						wakeups[i] = max(time.Since(time.Unix(0, ts)), 0)
					}
				})
			}
			wg.Wait()
			timer.Stop()
			allWakeups = append(allWakeups, wakeups...)
		}

		slices.Sort(allWakeups)
		p99 := time.Duration(0)
		if len(allWakeups) > 0 {
			idx := min((len(allWakeups)*99+99)/100-1, len(allWakeups)-1)
			p99 = allWakeups[idx]
		}
		b.ReportMetric(float64(totalCalls.Load())/float64(b.N), "authorize_calls/op")
		b.ReportMetric(float64(p99.Microseconds()), "p99_wakeup_us")
	}

	b.Run("baseline_per_request_200ms", func(b *testing.B) {
		run(b, func(ctx context.Context, a *codeAttempt, vendor adapter.Vendor) bool {
			return baselineRefreshed(ctx, a, vendor)
		})
	})

	b.Run("coalesced_backoff", func(b *testing.B) {
		run(b, func(ctx context.Context, a *codeAttempt, vendor adapter.Vendor) bool {
			return a.refreshed(ctx, vendor)
		})
	})
}
