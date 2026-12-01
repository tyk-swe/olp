package observability

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestReadyHandlerDistinguishesFailureFromStaleAndUncollected(t *testing.T) {
	t.Parallel()
	const problemPrefix = "https://openllmproxy.dev/problems/"

	readProblem := func(t *testing.T, cache *Cache) (int, string, string) {
		t.Helper()
		handler, err := NewHandler(cache)
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeMux().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
		var body struct {
			Type   string `json:"type"`
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode problem: %v (%q)", err, recorder.Body.String())
		}
		return recorder.Code, body.Type, body.Detail
	}

	t.Run("uncollected snapshot", func(t *testing.T) {
		t.Parallel()
		status, typ, _ := readProblem(t, NewCache())
		if status != http.StatusServiceUnavailable || typ != problemPrefix+"observability_snapshot_unavailable" {
			t.Fatalf("got status=%d type=%q", status, typ)
		}
	})

	t.Run("recent failure surfaces safe cause", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			err  error
			code string
		}{
			{errors.New("runtime_generation_unavailable"), "runtime_generation_unavailable"},
			{errors.New("api_key_authority_stale"), "api_key_authority_stale"},
			{errors.New("provider_transport_unavailable"), "provider_transport_unavailable"},
			{errors.New("database_unavailable: worker tasks: dial tcp 10.0.0.1:5432: i/o timeout"), "database_unavailable"},
			{errors.New("unexpected internal error"), "readiness_unavailable"},
		} {
			cache := NewCache()
			record(&cache.readiness, nil, tc.err)
			status, typ, detail := readProblem(t, cache)
			if status != http.StatusServiceUnavailable || typ != problemPrefix+tc.code {
				t.Errorf("%v: got status=%d type=%q, want 503 %s", tc.err, status, typ, problemPrefix+tc.code)
			}
			if tc.code == "database_unavailable" && detail != "Database readiness check failed." {
				t.Errorf("database failure leaked detail %q", detail)
			}
		}
	})

	t.Run("stale failure reports stale snapshot", func(t *testing.T) {
		t.Parallel()
		cache := NewCache()
		stale := time.Now().Add(-snapshotStaleAfter - time.Second)
		cache.readiness.Store(&snapshot[*Health]{
			Err:         errors.New("runtime_generation_unavailable"),
			LastAttempt: stale,
		})
		status, typ, _ := readProblem(t, cache)
		if status != http.StatusServiceUnavailable || typ != problemPrefix+"observability_snapshot_stale" {
			t.Fatalf("got status=%d type=%q", status, typ)
		}
	})

	t.Run("stale success reports stale snapshot", func(t *testing.T) {
		t.Parallel()
		cache := NewCache()
		stale := time.Now().Add(-snapshotStaleAfter - time.Second)
		cache.readiness.Store(&snapshot[*Health]{
			Value:       &Health{Status: StatusOK},
			LastAttempt: stale,
			LastSuccess: stale,
		})
		status, typ, _ := readProblem(t, cache)
		if status != http.StatusServiceUnavailable || typ != problemPrefix+"observability_snapshot_stale" {
			t.Fatalf("got status=%d type=%q", status, typ)
		}
	})

	t.Run("same-tick failure after success is not fresh", func(t *testing.T) {
		t.Parallel()
		now := time.Now()
		snap := snapshot[*Health]{
			Value:       &Health{Status: StatusOK},
			Err:         errors.New("runtime_generation_unavailable"),
			LastAttempt: now,
			LastSuccess: now,
		}
		if snap.current(now) {
			t.Fatal("snapshot with Err reported current=true")
		}
		cache := NewCache()
		cache.readiness.Store(&snap)
		handler, err := NewHandler(cache)
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeMux().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get(headerSnapshotFresh) != "0" {
			t.Fatalf("got status=%d fresh=%q", recorder.Code, recorder.Header().Get(headerSnapshotFresh))
		}
	})
}
