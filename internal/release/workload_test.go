package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
)

func testWorkloadFixture(authorityID string) (*Manager, *authorityState, workloadIssuer, workload.Mapping) {
	m := NewManager(ManagerConfig{})
	state := &authorityState{
		id:                 authorityID,
		loaded:             true,
		readAt:             time.Now(),
		workloadPrincipals: map[string]authority.Authority{},
	}
	m.authority.Store(state)
	issuer := workloadIssuer{
		ID:      "issuer-1",
		Creator: "creator-1",
	}
	mapping := workload.Mapping{
		Name:      "default",
		ProjectID: "project-1",
	}
	return m, state, issuer, mapping
}

func testWorkloadPrincipal(issuer workloadIssuer, mapping workload.Mapping, digest string) authority.Authority {
	projectID := mapping.ProjectID
	issuerID := issuer.ID
	return authority.Authority{
		ID:               "key-" + digest,
		LookupID:         "lookup-" + digest,
		ProjectID:        &projectID,
		WorkloadIssuerID: &issuerID,
		WorkloadDigest:   digest,
		WorkloadMapping:  mapping.Name,
	}
}

func TestRegisterWorkloadCoalescesSameDigest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, state, issuer, mapping := testWorkloadFixture("auth-1")
		const (
			workers   = 16
			digest    = "digest-shared"
			txLatency = 50 * time.Millisecond
		)

		var calls atomic.Int32
		m.registerWorkloadTx = func(ctx context.Context, _ *authorityState, iss workloadIssuer, mp workload.Mapping, d string) (authority.Authority, error) {
			calls.Add(1)
			select {
			case <-ctx.Done():
				return authority.Authority{}, ctx.Err()
			case <-time.After(txLatency):
				return testWorkloadPrincipal(iss, mp, d), nil
			}
		}

		results := make([]authority.Authority, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx], errs[idx] = m.registerWorkload(t.Context(), state, issuer, mapping, digest)
			}(i)
		}
		wg.Wait()

		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 registration transaction for %d concurrent same-digest requests, got %d", workers, got)
		}
		expected := testWorkloadPrincipal(issuer, mapping, digest)
		for i := range workers {
			if errs[i] != nil {
				t.Fatalf("worker %d returned unexpected error: %v", i, errs[i])
			}
			if results[i].ID != expected.ID || results[i].WorkloadDigest != expected.WorkloadDigest {
				t.Fatalf("worker %d got principal %+v, want %+v", i, results[i], expected)
			}
		}
		if cached, ok := m.currentAuthority().workloadPrincipals[digest]; !ok || cached.ID != expected.ID {
			t.Fatalf("expected updated authority cache to contain %q, got (%+v, %v)", digest, cached, ok)
		}
	})
}

func TestRegisterWorkloadParallelDistinctDigests(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, state, issuer, mapping := testWorkloadFixture("auth-1")
		const (
			workers   = 16
			txLatency = 50 * time.Millisecond
		)

		var calls, inFlight, maxInFlight atomic.Int32
		m.registerWorkloadTx = func(ctx context.Context, _ *authorityState, iss workloadIssuer, mp workload.Mapping, d string) (authority.Authority, error) {
			calls.Add(1)
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			select {
			case <-ctx.Done():
				return authority.Authority{}, ctx.Err()
			case <-time.After(txLatency):
				return testWorkloadPrincipal(iss, mp, d), nil
			}
		}

		start := time.Now()
		results := make([]authority.Authority, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				digest := fmt.Sprintf("digest-%d", idx)
				results[idx], errs[idx] = m.registerWorkload(t.Context(), state, issuer, mapping, digest)
			}(i)
		}
		wg.Wait()
		elapsed := time.Since(start)

		if got := calls.Load(); got != workers {
			t.Fatalf("expected %d transactions for distinct digests, got %d", workers, got)
		}
		if got := maxInFlight.Load(); got != workers {
			t.Fatalf("expected all %d distinct registrations to overlap in parallel, max in-flight was %d", workers, got)
		}
		if elapsed >= 2*txLatency {
			t.Fatalf("distinct registrations took %v, expected completion within one %v latency window", elapsed, txLatency)
		}
		curPrincipals := m.currentAuthority().workloadPrincipals
		for i := range workers {
			digest := fmt.Sprintf("digest-%d", i)
			if errs[i] != nil {
				t.Fatalf("worker %d returned unexpected error: %v", i, errs[i])
			}
			expected := testWorkloadPrincipal(issuer, mapping, digest)
			if results[i].ID != expected.ID {
				t.Fatalf("worker %d got principal ID %q, want %q", i, results[i].ID, expected.ID)
			}
			if cached, ok := curPrincipals[digest]; !ok || cached.ID != expected.ID {
				t.Fatalf("expected authority cache to retain distinct principal %q, got (%+v, %v)", digest, cached, ok)
			}
		}
	})
}

func TestRegisterWorkloadReusesUpdatedAuthorityCache(t *testing.T) {
	t.Parallel()
	m, preRegistrationState, issuer, mapping := testWorkloadFixture("auth-1")
	const digest = "digest-cached"

	var calls atomic.Int32
	m.registerWorkloadTx = func(_ context.Context, _ *authorityState, iss workloadIssuer, mp workload.Mapping, d string) (authority.Authority, error) {
		calls.Add(1)
		return testWorkloadPrincipal(iss, mp, d), nil
	}

	first, err := m.registerWorkload(t.Context(), preRegistrationState, issuer, mapping, digest)
	if err != nil {
		t.Fatalf("first registration failed: %v", err)
	}
	if _, knownInOldSnapshot := preRegistrationState.workloadPrincipals[digest]; knownInOldSnapshot {
		t.Fatal("pre-registration state snapshot should remain unmodified")
	}

	// Second caller still holds the pre-registration state pointer.
	second, err := m.registerWorkload(t.Context(), preRegistrationState, issuer, mapping, digest)
	if err != nil {
		t.Fatalf("second registration failed: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected second request with pre-registration state to reuse cache with 1 total tx, got %d", got)
	}
	if second.ID != first.ID {
		t.Fatalf("second request got principal ID %q, want %q", second.ID, first.ID)
	}
}

func TestRegisterWorkloadWaiterCancellationDoesNotAbortSharedTx(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, state, issuer, mapping := testWorkloadFixture("auth-1")
		const (
			digest    = "digest-cancel"
			txLatency = 50 * time.Millisecond
		)

		var calls atomic.Int32
		m.registerWorkloadTx = func(ctx context.Context, _ *authorityState, iss workloadIssuer, mp workload.Mapping, d string) (authority.Authority, error) {
			calls.Add(1)
			deadline, ok := ctx.Deadline()
			if !ok {
				return authority.Authority{}, errors.New("missing timeout on registration context")
			}
			if remaining := time.Until(deadline); remaining < workloadRegistrationTimeout-time.Second {
				return authority.Authority{}, fmt.Errorf("unexpected short registration deadline: %v", remaining)
			}
			select {
			case <-ctx.Done():
				return authority.Authority{}, ctx.Err()
			case <-time.After(txLatency):
				return testWorkloadPrincipal(iss, mp, d), nil
			}
		}

		ctxCanceled, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()

		var (
			errCanceled error
			principalOK authority.Authority
			errOK       error
			wg          sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, errCanceled = m.registerWorkload(ctxCanceled, state, issuer, mapping, digest)
		}()
		go func() {
			defer wg.Done()
			principalOK, errOK = m.registerWorkload(t.Context(), state, issuer, mapping, digest)
		}()
		wg.Wait()

		if !errors.Is(errCanceled, ErrStaleAuthority) {
			t.Fatalf("expired waiter got err=%v, want %v", errCanceled, ErrStaleAuthority)
		}
		if errOK != nil {
			t.Fatalf("healthy shared waiter failed: %v", errOK)
		}
		expected := testWorkloadPrincipal(issuer, mapping, digest)
		if principalOK.ID != expected.ID {
			t.Fatalf("healthy shared waiter got ID %q, want %q", principalOK.ID, expected.ID)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 shared transaction, got %d", got)
		}
	})
}

func TestRegisterWorkloadFailureAllowsRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, state, issuer, mapping := testWorkloadFixture("auth-1")
		const digest = "digest-retry"

		var calls atomic.Int32
		m.registerWorkloadTx = func(ctx context.Context, _ *authorityState, iss workloadIssuer, mp workload.Mapping, d string) (authority.Authority, error) {
			attempt := calls.Add(1)
			select {
			case <-ctx.Done():
				return authority.Authority{}, ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
			if attempt == 1 {
				return authority.Authority{}, errors.New("transient db failure")
			}
			return testWorkloadPrincipal(iss, mp, d), nil
		}

		errs := make([]error, 4)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_, errs[idx] = m.registerWorkload(t.Context(), state, issuer, mapping, digest)
			}(i)
		}
		wg.Wait()

		for i, err := range errs {
			if !errors.Is(err, ErrStaleAuthority) {
				t.Fatalf("waiter %d got err=%v, want %v", i, err, ErrStaleAuthority)
			}
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 failed attempt, got %d", got)
		}

		principal, err := m.registerWorkload(t.Context(), state, issuer, mapping, digest)
		if err != nil {
			t.Fatalf("retry after failure returned unexpected error: %v", err)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("expected 2 total attempts after retry, got %d", got)
		}
		if principal.ID != testWorkloadPrincipal(issuer, mapping, digest).ID {
			t.Fatalf("unexpected principal after retry: %+v", principal)
		}
	})
}

func TestRegisterWorkloadIsolatesAuthorityGenerations(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, state1, issuer, mapping := testWorkloadFixture("auth-1")
		state2 := &authorityState{
			id:                 "auth-2",
			loaded:             true,
			readAt:             time.Now(),
			workloadPrincipals: map[string]authority.Authority{},
		}
		const (
			digest    = "digest-gen"
			txLatency = 50 * time.Millisecond
		)

		var calls atomic.Int32
		m.registerWorkloadTx = func(ctx context.Context, st *authorityState, iss workloadIssuer, mp workload.Mapping, d string) (authority.Authority, error) {
			calls.Add(1)
			select {
			case <-ctx.Done():
				return authority.Authority{}, ctx.Err()
			case <-time.After(txLatency):
				p := testWorkloadPrincipal(iss, mp, d)
				p.ID = st.id + "-" + d
				return p, nil
			}
		}

		var (
			p1, p2     authority.Authority
			err1, err2 error
			wg         sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			p1, err1 = m.registerWorkload(t.Context(), state1, issuer, mapping, digest)
		}()
		go func() {
			defer wg.Done()
			p2, err2 = m.registerWorkload(t.Context(), state2, issuer, mapping, digest)
		}()
		wg.Wait()

		if err1 != nil || err2 != nil {
			t.Fatalf("unexpected errors: err1=%v err2=%v", err1, err2)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("expected distinct authority generations to run separately (2 calls), got %d", got)
		}
		if p1.ID != "auth-1-"+digest || p2.ID != "auth-2-"+digest {
			t.Fatalf("generations shared result: p1=%q p2=%q", p1.ID, p2.ID)
		}
	})
}

type workloadRoundTripFunc func(*http.Request) (*http.Response, error)

func (f workloadRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestAuthenticateContextCancelsSlowJWKSFetch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const (
			fetchLatency = 200 * time.Millisecond
			shortTimeout = 20 * time.Millisecond
			issuerURL    = "https://issuer.example"
			jwksURL      = "https://issuer.example/jwks"
		)
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		jwksBytes, err := json.Marshal(jose.JSONWebKeySet{
			Keys: []jose.JSONWebKey{{Key: pub, KeyID: "kid-1", Algorithm: string(jose.EdDSA), Use: "sig"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		var fetches atomic.Int32
		client := &http.Client{
			Transport: workloadRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				fetches.Add(1)
				select {
				case <-req.Context().Done():
					return nil, req.Context().Err()
				case <-time.After(fetchLatency):
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewReader(jwksBytes)),
						Header:     http.Header{},
						Request:    req,
					}, nil
				}
			}),
		}

		m := NewManager(ManagerConfig{IdentityClient: client})
		now := time.Now()
		state := &authorityState{
			id:     "auth-ctx",
			loaded: true,
			readAt: now,
			workloadIssuers: map[string]workloadIssuer{
				issuerURL: {
					ID: "issuer-ctx",
					Config: workload.Config{
						Name:               "slow",
						Issuer:             issuerURL,
						JWKSURL:            jwksURL,
						Enabled:            true,
						Algorithms:         []string{"EdDSA"},
						Audiences:          []string{"olp"},
						MaxLifetimeSeconds: 600,
					},
				},
			},
		}
		m.authority.Store(state)

		encode := base64.RawURLEncoding.EncodeToString
		claims := fmt.Sprintf(`{"iss":%q,"sub":"svc","aud":["olp"],"iat":%d,"exp":%d,"nbf":%d}`, issuerURL, now.Unix()-10, now.Unix()+300, now.Unix()-10)
		signingInput := encode([]byte(`{"alg":"EdDSA","kid":"kid-1"}`)) + "." + encode([]byte(claims))
		rawToken := signingInput + "." + encode(ed25519.Sign(priv, []byte(signingInput)))

		ctx, cancel := context.WithTimeout(t.Context(), shortTimeout)
		defer cancel()

		start := time.Now()
		_, err = m.AuthenticateContext(ctx, rawToken)
		elapsed := time.Since(start)

		if !errors.Is(err, ErrStaleAuthority) {
			t.Fatalf("AuthenticateContext with expired caller context got err=%v, want %v", err, ErrStaleAuthority)
		}
		if elapsed >= fetchLatency {
			t.Fatalf("AuthenticateContext waited %v, expected prompt return near %v", elapsed, shortTimeout)
		}
		// Advance fake time so the detached background singleflight fetch completes cleanly.
		time.Sleep(fetchLatency)
		synctest.Wait()
		if got := fetches.Load(); got != 1 {
			t.Fatalf("expected 1 JWKS fetch, got %d", got)
		}
	})
}

func BenchmarkRegisterWorkloadConcurrent(b *testing.B) {
	const (
		burstSize = 16
		txLatency = 1 * time.Millisecond
	)

	simulateTx := func(ctx context.Context, _ *authorityState, iss workloadIssuer, mp workload.Mapping, d string) (authority.Authority, error) {
		select {
		case <-ctx.Done():
			return authority.Authority{}, ctx.Err()
		case <-time.After(txLatency):
			return testWorkloadPrincipal(iss, mp, d), nil
		}
	}

	registerBaseline := func(m *Manager, mu *sync.Mutex, ctx context.Context, state *authorityState, issuer workloadIssuer, mapping workload.Mapping, digest string) (authority.Authority, error) {
		mu.Lock()
		defer mu.Unlock()
		a, err := simulateTx(ctx, state, issuer, mapping, digest)
		if err != nil {
			return authority.Authority{}, ErrStaleAuthority
		}
		m.authorityMu.Lock()
		if cur := m.currentAuthority(); cur.id == state.id {
			updated := *cur
			updated.workloadPrincipals = maps.Clone(cur.workloadPrincipals)
			if updated.workloadPrincipals == nil {
				updated.workloadPrincipals = map[string]authority.Authority{}
			}
			updated.workloadPrincipals[digest] = a
			m.authority.Store(&updated)
		}
		m.authorityMu.Unlock()
		return a, nil
	}

	cases := []struct {
		name     string
		distinct bool
	}{
		{name: "same_digest", distinct: false},
		{name: "distinct_digests", distinct: true},
	}

	for _, tc := range cases {
		b.Run("baseline_serialized/"+tc.name, func(b *testing.B) {
			m, _, issuer, mapping := testWorkloadFixture("auth-base")
			var globalMu sync.Mutex
			ctx := context.Background()
			for i := 0; b.Loop(); i++ {
				state := &authorityState{
					id:                 fmt.Sprintf("auth-base-%d", i),
					loaded:             true,
					readAt:             time.Now(),
					workloadPrincipals: map[string]authority.Authority{},
				}
				m.authority.Store(state)
				var wg sync.WaitGroup
				for w := range burstSize {
					wg.Add(1)
					go func(worker int) {
						defer wg.Done()
						digest := "digest-shared"
						if tc.distinct {
							digest = fmt.Sprintf("digest-%d", worker)
						}
						if _, err := registerBaseline(m, &globalMu, ctx, state, issuer, mapping, digest); err != nil {
							b.Errorf("baseline registration failed: %v", err)
						}
					}(w)
				}
				wg.Wait()
			}
		})

		b.Run("singleflight/"+tc.name, func(b *testing.B) {
			m, _, issuer, mapping := testWorkloadFixture("auth-sf")
			m.registerWorkloadTx = simulateTx
			ctx := context.Background()
			for i := 0; b.Loop(); i++ {
				state := &authorityState{
					id:                 fmt.Sprintf("auth-sf-%d", i),
					loaded:             true,
					readAt:             time.Now(),
					workloadPrincipals: map[string]authority.Authority{},
				}
				m.authority.Store(state)
				var wg sync.WaitGroup
				for w := range burstSize {
					wg.Add(1)
					go func(worker int) {
						defer wg.Done()
						digest := "digest-shared"
						if tc.distinct {
							digest = fmt.Sprintf("digest-%d", worker)
						}
						if _, err := m.registerWorkload(ctx, state, issuer, mapping, digest); err != nil {
							b.Errorf("singleflight registration failed: %v", err)
						}
					}(w)
				}
				wg.Wait()
			}
		})
	}
}
