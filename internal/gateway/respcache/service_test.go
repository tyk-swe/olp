package respcache

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/cache"
	cachepolicy "github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type memoryCache map[string]string

func (m memoryCache) Search(context.Context, ...string) ([]coordination.SearchDocument, error) {
	return nil, cache.ErrUnavailable
}

func (m memoryCache) Do(_ context.Context, a ...string) (any, error) {
	if m == nil {
		return nil, cache.ErrUnavailable
	}
	if a[2] == "1" {
		m[a[3]] = a[4]
		return int64(1), nil
	}
	key, bucket, read := a[len(a)-3], a[len(a)-2], a[len(a)-1]
	var entry string
	if read == "1" {
		entry = m[key]
	}
	return []any{key, bucket, entry, "project", "route"}, nil
}

func document(t *testing.T, raw string) oif.Document {
	t.Helper()
	d, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestExactCacheReplay(t *testing.T) {
	t.Parallel()
	ring, err := secrets.ParseRingWithUnwrapper(t.Context(), fmt.Appendf(nil, `{"active_version":1,"keys":[{"version":1,"key":%q}]}`, strings.Repeat("01", 32)), nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	store := &cache.Store{
		Client:       memoryCache{},
		Keys:         ring,
		Auth:         secrets.NewAuthKey([]byte(strings.Repeat("k", 32)), "test"),
		Installation: "test",
		Now:          func() time.Time { return now },
	}
	s := New(store)
	route := &routing.Route{
		ID:       "route",
		Slug:     "chat",
		Behavior: routing.Behavior{Cache: &cachepolicy.Policy{Mode: "exact", TTLSeconds: 60, CountHitsAgainst: []string{"tokens"}}},
	}
	attempt := routing.Attempt{ProviderID: "p", TargetID: "t", ProviderRevisionID: "rev", UpstreamModel: "upstream"}
	doc := document(t, `{"messages":[{"role":"user","content":"hello"}]}`)
	req := Request{
		Route:         route,
		Named:         route,
		KeyID:         "key",
		Snapshot:      (&routing.Snapshot{Providers: map[string]routing.Provider{"p": {ID: "p", RevisionID: "rev"}}}).ReadOnly(),
		Attempts:      []routing.Attempt{attempt},
		Document:      doc,
		Parsed:        &wire.Request{},
		Family:        wire.Chat,
		Operation:     "generation",
		Mode:          "unary",
		Now:           store.Now,
		Prepare:       func(*routing.Provider, routing.Attempt) (oif.Document, *fault.Error) { return doc, nil },
		CheckParallel: func(context.Context) error { return nil },
		RateCard:      func(string, time.Time) *rates.RoutingCardRevision { return nil },
	}
	lookup := func(x Request) *State {
		t.Helper()
		c, e := s.Initialize(&x)
		if e != nil || c == nil {
			t.Fatal(c, e)
		}
		if _, failure := s.Admit(t.Context(), c, &x, &x.Authority, quota.KeyRequest{}, nil); failure != nil {
			t.Fatal(failure)
		}
		return c
	}
	miss := lookup(req)
	if miss.Observe().Result != "miss" {
		t.Fatal(miss.Observe())
	}
	fact := events.AttemptFact{
		Class:              events.ClassSuccess,
		TargetID:           "t",
		ProviderID:         "p",
		ProviderRevisionID: "rev",
		UpstreamModel:      "upstream",
		Usage:              &wire.Usage{InputTokens: 8, OutputTokens: 4},
	}
	reply := &wire.Completion{Body: []byte("reply")}
	s.Store(miss, "generation", []events.AttemptFact{fact}, reply, nil, 200)
	if lookup(req).Hit() {
		t.Fatal("stored incomplete usage")
	}
	fact.UsageComplete = true
	s.Store(miss, "generation", []events.AttemptFact{fact}, reply, nil, 200)
	if miss.Observe().StoredBytes != len(reply.Body) {
		t.Fatal(miss.Observe())
	}
	now = now.Add(9 * time.Second)
	hit := lookup(req)
	headers := http.Header{}
	hit.Headers(headers)
	if !hit.Hit() || headers.Get("Age") != "9" || headers.Get("X-OLP-Cache") != "hit" || !bytes.Equal(hit.Completion().Body, reply.Body) {
		t.Fatal(headers)
	}
	evidence := hit.HitFact(attempt, "unary", now)
	if evidence.Class != events.ClassCacheHit || !evidence.UsageObserved || evidence.Usage.InputTokens != 8 || evidence.Cache.AgeSeconds != 9 {
		t.Fatal(evidence)
	}
	other := req
	other.KeyID = "other"
	if lookup(other).Observe().Result != "miss" {
		t.Fatal("cross-key replay")
	}
	noStore := req
	noStore.Directives = "no-store"
	if got := lookup(noStore); !got.Bypassed() || got.Observe().LookupReason != usage.CacheLookupNoStore {
		t.Fatal(got.Observe())
	}
	limited := req
	limited.Authority.Policy.TokensPerMinute = new(int64(10))
	refused, e := s.Initialize(&limited)
	if e != nil {
		t.Fatal(e)
	}
	adm := quota.NewAdmission(new(admission.Limiter), nil, nil, nil)
	if _, failure := s.Admit(t.Context(), refused, &limited, &limited.Authority, quota.KeyRequest{}, adm); failure == nil || failure.Code != "request_exceeds_token_limit" || refused.Hit() {
		t.Fatal("replayed without token admission", failure)
	}
	refresh := req
	refresh.Directives = "no-cache"
	if got := lookup(refresh); got.Hit() || got.Observe().LookupReason != usage.CacheLookupRefresh {
		t.Fatal(got.Observe())
	}
	stream := req
	stream.Mode = "streaming"
	capture := lookup(stream)
	frame := []byte("first")
	capture.CaptureFrame(frame)
	frame[0] = 'X'
	capture.CaptureFrame([]byte("second"))
	s.Store(capture, "generation", []events.AttemptFact{fact}, nil, nil, 200)
	replay := lookup(stream)
	if !replay.Hit() {
		t.Fatal(replay.Observe())
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var output string
	started, err := replay.Replay(ctx, func(b []byte) error { output += string(b); cancel(); return nil })
	if !started || err != context.Canceled || output != "first" {
		t.Fatal(started, err, output)
	}
	now = now.Add(time.Minute)
	if lookup(req).Hit() {
		t.Fatal("expired replay")
	}
	store.Client = memoryCache(nil)
	if got := lookup(req); !got.Bypassed() || !got.Observe().BackendIssue || got.Observe().LookupReason != usage.CacheLookupUnavailable {
		t.Fatal(got.Observe())
	}
}

func TestCacheEligibility(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"store":true}`,
		`{"background":true}`,
		`{"previous_response_id":"x"}`,
		`{"n":2}`,
		`{"messages":[{"content":[{"type":"input_image"}]}]}`,
		`{"generationConfig":{"candidateCount":2}}`,
	} {
		x := Request{
			Family:    wire.Chat,
			Operation: "generation",
			Mode:      "unary",
			Route:     &routing.Route{Behavior: routing.Behavior{Cache: &cachepolicy.Policy{Mode: "exact"}}},
			Document:  document(t, raw),
			Attempts:  []routing.Attempt{{}},
		}
		c, e := New(&cache.Store{}).Initialize(&x)
		if e != nil || c == nil || !c.Bypassed() {
			t.Fatal(raw, c, e)
		}
	}
}

func TestSemanticBucketPreservesHistoryAndSettings(t *testing.T) {
	t.Parallel()
	bucket := func(history, query string, limit int) string {
		t.Helper()
		d := document(t, fmt.Sprintf(`{"messages":[{"role":"assistant","content":%q},{"role":"user","content":[{"type":"text","text":%q}]}],"max_tokens":%d}`, history, query, limit))
		if _, _, ok := semanticInput(d, false); ok {
			t.Fatal("history accepted without multiturn")
		}
		key, text, ok := semanticInput(d, true)
		if !ok || text != query {
			t.Fatal(text, ok)
		}
		return string(key)
	}
	first := bucket("a", "one", 10)
	if first != bucket("a", "two", 10) || first == bucket("b", "one", 10) || first == bucket("a", "one", 20) {
		t.Fatal("semantic match crossed context or included query")
	}
}

func TestEmbeddingHonorsRouteLimitsAndSeparatesVectorSpaces(t *testing.T) {
	t.Parallel()
	x := Request{Now: time.Now, Snapshot: (&routing.Snapshot{Routes: map[string]routing.Route{"embed": {Slug: "embed"}}}).ReadOnly()}
	service := New(nil)
	if _, _, err := service.embedding(t.Context(), &x, "embed", "query"); err == nil {
		t.Fatal("unauthorized embedding")
	}
	x.Authority.Policy = authority.KeyPolicy{
		Scopes: []string{"inference"}, RequestsPerMinute: new(int64(10)), MaxConcurrency: new(int64(1)), TokensPerMinute: new(int64(100)),
		RouteLimits: authority.RouteLimits{"embed": {RequestsPerMinute: new(int64(5))}},
	}
	embed := func(revision, raw, class string) ([]float32, string, error) {
		req := x
		req.Embed = func(_ context.Context, route *routing.Route, a authority.Authority, body []byte) ([]byte, events.AttemptFact, error) {
			var payload struct{ Model, Input string }
			if err := json.Unmarshal(body, &payload); err != nil || payload.Model != route.Slug || payload.Input != "query" {
				t.Fatal(string(body), err)
			}
			if a.Policy.MaxConcurrency != nil ||
				a.Policy.RequestsPerMinute != nil ||
				*a.Policy.TokensPerMinute != 100 ||
				*a.Policy.RouteLimits["embed"].RequestsPerMinute != 5 {
				t.Fatal(a.Policy)
			}
			return []byte(raw), events.AttemptFact{ProviderID: "p", UpstreamModel: "m", ProviderRevisionID: revision, Class: class}, nil
		}
		return service.embedding(t.Context(), &req, "embed", "query")
	}
	const valid = `{"data":[{"embedding":[1,2]}]}`
	vector, space, err := embed("a", valid, events.ClassSuccess)
	if err != nil || len(vector) != 2 || vector[1] != 2 || space == "" {
		t.Fatal(vector, space, err)
	}
	if _, other, err := embed("b", valid, events.ClassSuccess); err != nil || space == other {
		t.Fatal(other, err)
	}
	if _, _, err := embed("a", valid, "timeout"); err == nil {
		t.Fatal("failed attempt supplied embedding")
	}
	if _, _, err := embed("a", `{"data":[{"embedding":[0,0]}]}`, events.ClassSuccess); err == nil {
		t.Fatal("zero vector accepted")
	}
}
