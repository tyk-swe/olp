package egressproxy

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

type authorizer struct {
	source string
	runner Runner
}

func (a *authorizer) StageSource(_ context.Context, hash string) (string, error) {
	if hash != protocol.Digest([]byte("stage-token")) || a.source == "" {
		return "", errors.New("inactive job")
	}
	return a.source, nil
}

func (a *authorizer) Runner(_ context.Context, hash string) (Runner, error) {
	if hash != protocol.Digest([]byte("runner-token")) || a.runner.RunnerID == "" {
		return Runner{}, errors.New("inactive runner")
	}
	return a.runner, nil
}

func newProxy(t *testing.T, a *authorizer) *Server {
	t.Helper()
	s, err := NewServer(Config{Authorizer: a})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func basic(credentials string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(credentials))
}

func request(role, target string) *http.Request {
	method := http.MethodConnect
	if strings.Contains(target, "://") {
		method = http.MethodGet
	}
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set("Proxy-Authorization", basic(role+":"+role+"-token"))
	return r
}

// checkStatus and checkPublicTarget report with t.Error because the coalescing
// tests call them from their own goroutines.
func checkStatus(t *testing.T, s *Server, r *http.Request, want int) {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != want || want == 407 && w.Header().Get("Proxy-Authenticate") == "" {
		t.Errorf("%s got %d, want %d with appropriate challenge", r.Host, w.Code, want)
	}
}

func TestProxyAuthentication(t *testing.T) {
	t.Parallel()
	s := newProxy(t, &authorizer{source: "npm:pkg", runner: Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist}})
	for _, values := range [][]string{
		nil, {"Basic %"}, {"Bearer abc"}, {basic("stage:")}, {basic("other:runner-token")},
		{basic("runner:stage-token")}, {basic("stage:runner-token")}, {basic("runner:runner-token"), basic("runner:runner-token")},
	} {
		r := request("runner", "blocked.test:443")
		r.Header["Proxy-Authorization"] = values
		r.Header.Set("Authorization", basic("runner:runner-token"))
		checkStatus(t, s, r, 407)
	}
}

func checkPublicTarget(t *testing.T, s *Server, role, addr string) {
	t.Helper()
	r := request(role, addr)
	g, ok := s.authenticate(t.Context(), r.Header)
	if !ok {
		t.Error("authentication failed")
		return
	}
	target, allowed := g.destination(requestOrigin(r))
	if !allowed || target.Address != strings.ToLower(addr) {
		t.Errorf("unexpected decision for %s", addr)
		return
	}
	for _, host := range []string{"127.0.0.1", "10.0.0.2", "169.254.169.254", "::1"} {
		if _, err := target.Policy.Resolve(t.Context(), host); !errors.Is(err, egress.ErrUnsafeDestination) {
			t.Errorf("%s policy accepted %s", addr, host)
		}
	}
}

func TestStageOrigins(t *testing.T) {
	t.Parallel()
	a := &authorizer{source: "npm:pkg"}
	s := newProxy(t, a)
	for _, host := range []string{"registry.npmjs.org", "github.com", "raw.githubusercontent.com", "codeload.github.com"} {
		checkPublicTarget(t, s, "stage", host+":443")
	}
	for _, target := range []string{"repo.test:443", "github.com.evil.test:443", "github.com:8443", "http://github.com/path"} {
		checkStatus(t, s, request("stage", target), 403)
	}
	stageHash := protocol.Digest([]byte("stage-token"))
	for _, prefix := range []string{"https://", "git+https://"} {
		a.source = prefix + "repo.test/project#main"
		s.InvalidateStage(stageHash)
		checkPublicTarget(t, s, "stage", "REPO.test:443")
		checkStatus(t, s, request("stage", "sub.repo.test:443"), 403)
	}
	a.source = "http://repo.test/project"
	s.InvalidateStage(stageHash)
	checkStatus(t, s, request("stage", "repo.test:443"), 403)
	a.source = "https://10.1.2.3/repo#main"
	s.InvalidateStage(stageHash)
	checkStatus(t, s, request("stage", "10.1.2.3:443"), 403)
	a.source = ""
	s.InvalidateStage(stageHash)
	checkStatus(t, s, request("stage", "github.com:443"), 407)
}

func TestPublicHTTPS(t *testing.T) {
	t.Parallel()
	s := newProxy(t, &authorizer{runner: Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressPublicHTTPS}})
	checkPublicTarget(t, s, "runner", "public.test:443")
	for _, target := range []string{"http://public.test/path", "https://public.test/path", "public.test:80", "public.test:8443", "localhost:443", "127.0.0.1:443", "[::1]:443", "[::ffff:10.0.0.1]:443", "169.254.169.254:443", "192.168.1.1:443", "172.16.1.1:443", "[fe80::1]:443"} {
		checkStatus(t, s, request("runner", target), 403)
	}
}

func TestAllowlistHTTP(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Proxy-Connection") != "" || r.URL.RequestURI() != "/path?q=value" {
			w.WriteHeader(400)
			return
		}
		w.WriteHeader(204)
	}))
	defer upstream.Close()
	s := newProxy(t, &authorizer{runner: Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist, AllowedOrigins: []string{upstream.URL}}})
	r := request("runner", upstream.URL+"/path?q=value")
	r.Header.Set("Proxy-Connection", "keep-alive")
	checkStatus(t, s, r, 204)
	checkStatus(t, s, request("runner", upstream.Listener.Addr().String()), 403)
}

func TestAllowlistTunnelAndShutdown(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer upstream.Close()
	addr := upstream.Listener.Addr().String()
	s := newProxy(t, &authorizer{runner: Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist, AllowedOrigins: []string{"https://" + addr}}})
	server := s.HTTPServer("127.0.0.1:0")
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	go func() { _ = server.Serve(listener) }()
	conn, err := net.DialTimeout("tcp", listener.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: %s\r\n\r\nGET / HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr, basic("runner:runner-token"), addr)
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	for _, status := range []int{200, 204} {
		resp, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Fatalf("got %d want %d", resp.StatusCode, status)
		}
	}
	if err := server.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("tunnel still open after shutdown: %v", err)
	}
}

func TestBlockedOrigins(t *testing.T) {
	t.Parallel()
	a := &authorizer{runner: Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist, AllowedOrigins: []string{"https://api.test"}}}
	var last protocol.BlockedOriginEvent
	s, err := NewServer(Config{Authorizer: a, OnBlocked: func(_ context.Context, id string, e protocol.BlockedOriginEvent) {
		if id != "r" {
			t.Errorf("unexpected runner %s", id)
		}
		last = e
	}})
	if err != nil {
		t.Fatal(err)
	}
	for i := range historyLimit {
		checkStatus(t, s, request("runner", fmt.Sprintf("api.test:%d", 1000+i)), 403)
	}
	checkStatus(t, s, request("runner", "http://api.test/path?secret=x"), 403)
	events := s.BlockedOrigins(t.Context(), "r")
	if len(events) != historyLimit || events[0] != last || last.Method != "GET" || last.Origin != "http://api.test" || last.OccurredAt.IsZero() || events[len(events)-1].Origin != "https://api.test:1001" {
		t.Fatal("incorrect denial history")
	}
	if len(s.BlockedOrigins(t.Context(), "other")) != 0 {
		t.Fatal("shared history across runners")
	}
}

func TestRunnerCache(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for _, kind := range []string{"runner", "build", "expiry"} {
			a := &authorizer{runner: Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist}}
			s := newProxy(t, a)
			r := request("runner", "blocked.test:443")
			checkStatus(t, s, r, 403)
			a.runner = Runner{}
			s.InvalidateRunner("other")
			s.InvalidateBuild("other")
			checkStatus(t, s, r, 403)
			switch kind {
			case "runner":
				s.InvalidateRunner("r")
			case "build":
				s.InvalidateBuild("b")
			case "expiry":
				time.Sleep(6 * time.Second)
			}
			checkStatus(t, s, r, 407)
		}
	})
}

func TestAllowlistHTTPS(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.Header.Get("Proxy-Authorization") != "" {
			w.WriteHeader(400)
			return
		}
		w.WriteHeader(204)
	}))
	defer upstream.Close()
	s := newProxy(t, &authorizer{runner: Runner{
		RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist, AllowedOrigins: []string{upstream.URL},
	}})
	proxy := httptest.NewServer(s.Handler())
	defer proxy.Close()
	client := upstream.Client()
	client.Timeout = 5 * time.Second
	client.Transport.(*http.Transport).Proxy = http.ProxyURL(&url.URL{
		Scheme: "http", Host: proxy.Listener.Addr().String(), User: url.UserPassword("runner", "runner-token"),
	})
	defer client.CloseIdleConnections()
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 204 {
		t.Fatalf("unexpected HTTPS response %d", resp.StatusCode)
	}
}

func TestConcurrentDenials(t *testing.T) {
	t.Parallel()
	s := newProxy(t, &authorizer{runner: Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist}})
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			s.InvalidateBuild("b")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, request("runner", fmt.Sprintf("blocked%d.test:443", i)))
			if w.Code != 403 {
				t.Errorf("unexpected status %d", w.Code)
			}
		})
	}
	wg.Wait()
	seen := make(map[string]bool)
	for _, event := range s.BlockedOrigins(t.Context(), "r") {
		seen[event.Origin] = true
	}
	if len(seen) != 32 {
		t.Fatalf("recorded %d of 32 origins", len(seen))
	}
}

type funcAuthorizer struct {
	stage  func(context.Context, string) (string, error)
	runner func(context.Context, string) (Runner, error)
}

func (f funcAuthorizer) StageSource(ctx context.Context, hash string) (string, error) {
	return f.stage(ctx, hash)
}

func (f funcAuthorizer) Runner(ctx context.Context, hash string) (Runner, error) {
	return f.runner(ctx, hash)
}

func TestRunnerCoalescingAfterExpiry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{}, 2)
		release := make(chan struct{})
		s, err := NewServer(Config{Authorizer: funcAuthorizer{
			runner: func(_ context.Context, _ string) (Runner, error) {
				n := calls.Add(1)
				if n == 2 {
					started <- struct{}{}
					<-release
				}
				return Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist}, nil
			},
		}})
		if err != nil {
			t.Fatal(err)
		}

		// Populate cache initially.
		checkStatus(t, s, request("runner", "blocked.test:443"), 403)
		if got := calls.Load(); got != 1 {
			t.Fatalf("initial calls = %d, want 1", got)
		}

		// Advance past 5-second TTL so the entry expires.
		time.Sleep(6 * time.Second)

		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				checkStatus(t, s, request("runner", "blocked.test:443"), 403)
			})
		}
		<-started
		synctest.Wait()
		close(release)
		wg.Wait()

		if got := calls.Load(); got != 2 {
			t.Fatalf("total Runner calls = %d, want 2 (1 initial + 1 coalesced after expiry)", got)
		}
	})
}

func TestStageCoalescingAndCache(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{}, 2)
		release := make(chan struct{})
		s, err := NewServer(Config{Authorizer: funcAuthorizer{
			stage: func(_ context.Context, _ string) (string, error) {
				n := calls.Add(1)
				if n == 1 {
					started <- struct{}{}
					<-release
				}
				return "https://repo.test/project#main", nil
			},
		}})
		if err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				checkPublicTarget(t, s, "stage", "repo.test:443")
			})
		}
		<-started
		synctest.Wait()
		close(release)
		wg.Wait()

		// Subsequent request within 5s TTL should hit cache.
		checkPublicTarget(t, s, "stage", "registry.npmjs.org:443")
		if got := calls.Load(); got != 1 {
			t.Fatalf("StageSource calls within TTL = %d, want 1", got)
		}

		// Advance past 5s TTL; next request should refresh.
		time.Sleep(6 * time.Second)
		checkPublicTarget(t, s, "stage", "github.com:443")
		if got := calls.Load(); got != 2 {
			t.Fatalf("StageSource calls after expiry = %d, want 2", got)
		}

		// Explicit InvalidateStage evicts cached grant immediately.
		s.InvalidateStage(protocol.Digest([]byte("stage-token")))
		checkPublicTarget(t, s, "stage", "github.com:443")
		if got := calls.Load(); got != 3 {
			t.Fatalf("StageSource calls after InvalidateStage = %d, want 3", got)
		}
	})
}

func TestNegativeCachingAndTransientErrors(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var runnerCalls, stageCalls atomic.Int32
		var runnerErr, stageErr error
		var runnerVal Runner
		var stageVal string
		var mu sync.Mutex

		s, err := NewServer(Config{Authorizer: funcAuthorizer{
			runner: func(_ context.Context, _ string) (Runner, error) {
				runnerCalls.Add(1)
				mu.Lock()
				defer mu.Unlock()
				return runnerVal, runnerErr
			},
			stage: func(_ context.Context, _ string) (string, error) {
				stageCalls.Add(1)
				mu.Lock()
				defer mu.Unlock()
				return stageVal, stageErr
			},
		}})
		if err != nil {
			t.Fatal(err)
		}

		// Definitive denial (pgx.ErrNoRows) is cached for 1 second.
		mu.Lock()
		runnerErr = pgx.ErrNoRows
		stageErr = sql.ErrNoRows
		mu.Unlock()

		for range 5 {
			checkStatus(t, s, request("runner", "blocked.test:443"), 407)
			checkStatus(t, s, request("stage", "github.com:443"), 407)
		}
		if got := runnerCalls.Load(); got != 1 {
			t.Fatalf("runner calls during negative cache window = %d, want 1", got)
		}
		if got := stageCalls.Load(); got != 1 {
			t.Fatalf("stage calls during negative cache window = %d, want 1", got)
		}

		// After 1 second, negative cache expires and queries again.
		time.Sleep(1100 * time.Millisecond)

		// Transient database/timeout errors are NOT cached.
		mu.Lock()
		runnerErr = context.DeadlineExceeded
		stageErr = errors.New("connection reset by peer")
		mu.Unlock()

		checkStatus(t, s, request("runner", "blocked.test:443"), 407)
		checkStatus(t, s, request("stage", "github.com:443"), 407)
		if got := runnerCalls.Load(); got != 2 {
			t.Fatalf("runner calls after first transient error = %d, want 2", got)
		}
		if got := stageCalls.Load(); got != 2 {
			t.Fatalf("stage calls after first transient error = %d, want 2", got)
		}

		// Recover immediately: because transient errors were not cached, next call succeeds.
		mu.Lock()
		runnerErr = nil
		runnerVal = Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist}
		stageErr = nil
		stageVal = "npm:pkg"
		mu.Unlock()

		checkStatus(t, s, request("runner", "blocked.test:443"), 403)
		checkPublicTarget(t, s, "stage", "github.com:443")
		if got := runnerCalls.Load(); got != 3 {
			t.Fatalf("runner calls after recovery = %d, want 3", got)
		}
		if got := stageCalls.Load(); got != 3 {
			t.Fatalf("stage calls after recovery = %d, want 3", got)
		}
	})
}

func TestInFlightInvalidationPreventsStaleCache(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"build", "runner", "stage"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				started := make(chan struct{}, 1)
				release := make(chan struct{})
				s, err := NewServer(Config{Authorizer: funcAuthorizer{
					runner: func(_ context.Context, _ string) (Runner, error) {
						if calls.Add(1) == 1 {
							started <- struct{}{}
							<-release
							return Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist}, nil
						}
						return Runner{}, pgx.ErrNoRows
					},
					stage: func(_ context.Context, _ string) (string, error) {
						if calls.Add(1) == 1 {
							started <- struct{}{}
							<-release
							return "npm:pkg", nil
						}
						return "", pgx.ErrNoRows
					},
				}})
				if err != nil {
					t.Fatal(err)
				}

				role := "runner"
				target := "blocked.test:443"
				if kind == "stage" {
					role = "stage"
					target = "github.com:443"
				}

				done := make(chan struct{})
				go func() {
					defer close(done)
					r := request(role, target)
					if _, ok := s.authenticate(t.Context(), r.Header); !ok {
						t.Error("expected initial in-flight lookup to return its result")
					}
				}()

				<-started
				switch kind {
				case "build":
					s.InvalidateBuild("b")
				case "runner":
					s.InvalidateRunner("r")
				case "stage":
					s.InvalidateStage(protocol.Digest([]byte("stage-token")))
				}
				// A caller arriving after revocation must not join the old lookup.
				denied := make(chan bool, 1)
				go func() {
					_, ok := s.authenticate(t.Context(), request(role, target).Header)
					denied <- !ok
				}()
				synctest.Wait()
				close(release)
				<-done
				if !<-denied {
					t.Error("request after invalidation used a stale grant")
				}

				// The original lookup must not overwrite the fresh denial.
				checkStatus(t, s, request(role, target), 407)
				if got := calls.Load(); got != 2 {
					t.Fatalf("%s lookup calls = %d, want 2", kind, got)
				}
			})
		})
	}
}

func TestCallerCancelDoesNotFailCoalescedWaiters(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		s, err := NewServer(Config{Authorizer: funcAuthorizer{
			runner: func(ctx context.Context, _ string) (Runner, error) {
				calls.Add(1)
				started <- struct{}{}
				select {
				case <-release:
					return Runner{RunnerID: "r", BuildID: "b", EgressMode: protocol.EgressAllowlist}, nil
				case <-ctx.Done():
					return Runner{}, ctx.Err()
				}
			},
		}})
		if err != nil {
			t.Fatal(err)
		}

		ctx1, cancel1 := context.WithCancel(t.Context())
		defer cancel1()

		res1 := make(chan bool, 1)
		go func() {
			_, ok := s.authenticate(ctx1, request("runner", "blocked.test:443").Header)
			res1 <- ok
		}()
		<-started

		res2 := make(chan bool, 1)
		go func() {
			_, ok := s.authenticate(t.Context(), request("runner", "blocked.test:443").Header)
			res2 <- ok
		}()
		synctest.Wait()

		// Cancel caller 1 while the lookup is in flight.
		cancel1()
		if ok := <-res1; ok {
			t.Fatal("expected canceled caller to fail authentication")
		}

		// Release the shared lookup; caller 2 must still succeed.
		close(release)
		if ok := <-res2; !ok {
			t.Fatal("expected waiting caller to succeed after first caller canceled")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("Runner calls = %d, want 1", got)
		}
	})
}

func TestCacheLimitEvictsExpiredEntries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, err := NewServer(Config{Authorizer: funcAuthorizer{
			stage: func(_ context.Context, _ string) (string, error) {
				return "npm:pkg", nil
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		s.cache.Lock()
		for i := range cacheLimit {
			s.cache.entries[fmt.Sprintf("stage:expired-%d", i)] = cacheEntry{
				role:    "stage",
				grant:   grant{source: "npm:pkg"},
				allowed: true,
				expires: now.Add(-time.Second),
			}
		}
		s.cache.Unlock()

		// New lookup should evict expired entries and insert the new entry.
		checkPublicTarget(t, s, "stage", "github.com:443")

		s.cache.Lock()
		n := len(s.cache.entries)
		s.cache.Unlock()
		if n != 1 {
			t.Fatalf("cache entries after expired eviction = %d, want 1", n)
		}
	})
}
