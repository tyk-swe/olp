package workload

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

type fakeTransport struct {
	bodies  map[string][]byte
	counts  map[string]int
	failing map[string]bool
}

func (f *fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	url := req.URL.String()
	f.counts[url]++
	if f.failing[url] {
		return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(bytes.NewReader(nil)), Header: http.Header{}, Request: req}, nil
	}
	body, ok := f.bodies[url]
	if !ok {
		return nil, errors.New("unknown url")
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: http.Header{}, Request: req}, nil
}

func jwksBody(t *testing.T, kid string) []byte {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: public, KeyID: kid, Algorithm: string(jose.EdDSA), Use: "sig"}}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestKeysSweepsStaleIssuers(t *testing.T) {
	t.Parallel()
	const (
		urlA = "https://a.example/jwks"
		urlB = "https://b.example/jwks"
	)
	transport := &fakeTransport{
		bodies:  map[string][]byte{urlA: jwksBody(t, "kid-a"), urlB: jwksBody(t, "kid-b")},
		counts:  map[string]int{},
		failing: map[string]bool{},
	}
	cache := NewCache(&http.Client{Transport: transport})
	t0 := time.Date(2026, time.November, 16, 10, 0, 0, 0, time.UTC)
	keys, err := cache.Keys(t.Context(), "issuer-a", urlA, "kid-a", t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := keys["kid-a"]; !ok || transport.counts[urlA] != 1 {
		t.Fatalf("got keys %v after %d fetches at t0, want kid-a after one fetch", keys, transport.counts[urlA])
	}
	transport.failing[urlA] = true
	if _, err := cache.Keys(t.Context(), "issuer-a", urlA, "kid-a", t0.Add(9*time.Minute+55*time.Second)); !errors.Is(err, ErrKeys) {
		t.Fatalf("got %v for a stale issuer whose refresh failed, want %v", err, ErrKeys)
	}
	if transport.counts[urlA] != 2 {
		t.Fatalf("got %d fetches after the failed refresh, want 2", transport.counts[urlA])
	}
	transport.failing[urlA] = false
	keys, err = cache.Keys(t.Context(), "issuer-b", urlB, "kid-b", t0.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := keys["kid-b"]; !ok {
		t.Fatalf("got keys %v for issuer B, want kid-b", keys)
	}
	keys, err = cache.Keys(t.Context(), "issuer-a", urlA, "kid-a", t0.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("got %v for issuer A after issuer B was served, want a refetch", err)
	}
	if _, ok := keys["kid-a"]; !ok || transport.counts[urlA] != 3 {
		t.Fatalf("got keys %v after %d fetches, want kid-a after a third fetch", keys, transport.counts[urlA])
	}
}

func TestKeyRotationAndFailureBackoff(t *testing.T) {
	t.Parallel()
	const a, b = "https://a.test", "https://b.test"
	transport := &fakeTransport{bodies: map[string][]byte{a: jwksBody(t, "old"), b: jwksBody(t, "new")}, counts: map[string]int{}, failing: map[string]bool{}}
	cache := NewCache(&http.Client{Transport: transport})
	check := func(second int64, url, kid, want string, calls int) {
		t.Helper()
		keys, err := cache.Keys(t.Context(), "issuer", url, kid, time.Unix(1000+second, 0))
		if transport.counts[url] != calls {
			t.Fatalf("at %d got %d calls, want %d", second, transport.counts[url], calls)
		}
		if want == "" {
			if !errors.Is(err, ErrKeys) || len(keys) != 0 {
				t.Fatal(keys, err)
			}
			return
		}
		if err != nil || len(keys) != 1 || keys[want].KeyID != want {
			t.Fatal(second, keys, err)
		}
	}
	check(0, a, "old", "old", 1)
	transport.bodies[a] = jwksBody(t, "rotated")
	check(14, a, "rotated", "old", 1)
	check(15, a, "rotated", "rotated", 2)
	check(40, a, "rotated", "rotated", 2)
	transport.failing[a] = true
	check(41, a, "missing", "rotated", 3)
	check(315, a, "rotated", "", 4)
	transport.failing[a] = false
	check(329, a, "rotated", "", 4)
	check(330, a, "rotated", "rotated", 5)
	check(331, b, "new", "new", 1)
}

func TestBackgroundRefreshReplacesUsableKeys(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const url = "https://issuer.test/keys"
		transport := &fakeTransport{bodies: map[string][]byte{url: jwksBody(t, "first")}, counts: map[string]int{}}
		cache := NewCache(&http.Client{Transport: transport})
		start := time.Unix(1000, 0)
		if _, err := cache.Keys(t.Context(), "issuer", url, "first", start); err != nil {
			t.Fatal(err)
		}
		transport.bodies[url] = jwksBody(t, "second")
		keys, err := cache.Keys(t.Context(), "issuer", url, "first", start.Add(time.Minute))
		if err != nil || keys["first"].KeyID != "first" {
			t.Fatal("lost usable key during refresh", err)
		}
		synctest.Wait()
		refreshed, err := cache.Keys(t.Context(), "issuer", url, "second", start.Add(time.Minute+time.Second))
		if err != nil || len(refreshed) != 1 || refreshed["second"].KeyID != "second" || transport.counts[url] != 2 {
			t.Error("refresh failed to replace keys", err)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestKeysWaiterCancellationDoesNotAbortSharedFetch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const (
			url          = "https://slow.example/jwks"
			fetchLatency = 200 * time.Millisecond
			shortTimeout = 20 * time.Millisecond
		)
		body := jwksBody(t, "kid-slow")
		var calls atomic.Int32
		started := make(chan struct{})
		transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-time.After(fetchLatency):
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(body)),
					Header:     http.Header{},
					Request:    req,
				}, nil
			}
		})
		cache := NewCache(&http.Client{Transport: transport})
		now := time.Date(2026, time.November, 16, 10, 0, 0, 0, time.UTC)

		shortCtx, cancelShort := context.WithTimeout(t.Context(), shortTimeout)
		defer cancelShort()

		var (
			shortErr     error
			shortElapsed time.Duration
			peerKeys     map[string]jose.JSONWebKey
			peerErr      error
			wg           sync.WaitGroup
		)
		wg.Go(func() {
			start := time.Now()
			_, shortErr = cache.Keys(shortCtx, "issuer-slow", url, "kid-slow", now)
			shortElapsed = time.Since(start)
		})
		wg.Go(func() {
			<-started
			peerKeys, peerErr = cache.Keys(t.Context(), "issuer-slow", url, "kid-slow", now)
		})
		wg.Wait()

		if !errors.Is(shortErr, ErrKeys) {
			t.Fatalf("short-timeout caller got err=%v, want %v", shortErr, ErrKeys)
		}
		if shortElapsed >= fetchLatency {
			t.Fatalf("short-timeout caller waited %v (expected prompt return near %v, well under %v fetch)", shortElapsed, shortTimeout, fetchLatency)
		}
		if peerErr != nil {
			t.Fatalf("peer caller failed: %v", peerErr)
		}
		if _, ok := peerKeys["kid-slow"]; !ok {
			t.Fatalf("peer caller got keys %v, want kid-slow", peerKeys)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 coalesced JWKS fetch, got %d", got)
		}
	})
}

func BenchmarkCacheKeysHotPath(b *testing.B) {
	for _, issuerCount := range []int{1, 50, 200, 500} {
		b.Run(fmt.Sprintf("issuers=%d", issuerCount), func(b *testing.B) {
			bodies := make(map[string][]byte, issuerCount)
			ids := make([]string, issuerCount)
			urls := make([]string, issuerCount)
			kids := make([]string, issuerCount)
			for i := range issuerCount {
				public, _, err := ed25519.GenerateKey(rand.Reader)
				if err != nil {
					b.Fatal(err)
				}
				kid := fmt.Sprintf("kid-%d", i)
				body, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: public, KeyID: kid, Algorithm: string(jose.EdDSA), Use: "sig"}}})
				if err != nil {
					b.Fatal(err)
				}
				ids[i] = fmt.Sprintf("issuer-%d", i)
				urls[i] = fmt.Sprintf("https://issuer-%d.example/jwks", i)
				kids[i] = kid
				bodies[urls[i]] = body
			}
			transport := &fakeTransport{bodies: bodies, counts: map[string]int{}, failing: map[string]bool{}}
			cache := NewCache(&http.Client{Transport: transport})
			base := time.Date(2026, time.November, 16, 10, 0, 0, 0, time.UTC)
			ctx := b.Context()
			for i := range issuerCount {
				if _, err := cache.Keys(ctx, ids[i], urls[i], kids[i], base); err != nil {
					b.Fatal(err)
				}
			}
			hitTime := base.Add(10 * time.Second)
			var seq atomic.Uint64
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					idx := int(seq.Add(1) % uint64(issuerCount))
					if _, err := cache.Keys(ctx, ids[idx], urls[idx], kids[idx], hitTime); err != nil {
						b.Error(err)
					}
				}
			})
		})
	}
}
