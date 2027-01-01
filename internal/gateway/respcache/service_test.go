package respcache

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/cache"
	cachepolicy "github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/oif/canonical"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/scripts"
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

func document(t testing.TB, raw string) oif.Document {
	t.Helper()
	d, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestExactCacheReplay(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	store, req := exactCacheRequest(t, &now)
	s := New(store)
	attempt := req.Attempts[0]
	lookup := func(x Request) *State {
		t.Helper()
		c, e := s.Initialize(&x)
		if e != nil || c == nil {
			t.Fatal(c, e)
		}
		if _, failure := s.Admit(t.Context(), c, &x, x.Authority.LimitsFor(x.Named.Slug), quota.KeyRequest{}, nil); failure != nil {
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
	if _, failure := s.Admit(t.Context(), refused, &limited, limited.Authority.LimitsFor(limited.Named.Slug), quota.KeyRequest{}, adm); failure == nil || failure.Code != "request_exceeds_token_limit" || refused.Hit() {
		t.Fatal("replayed without token admission", failure)
	}
	budgeted := req
	budgeted.Authority.EndUserDigest = "caller"
	budgeted.Authority.Policy.EndUserPolicy = &authority.EndUserPolicy{
		Defaults:  authority.AdmissionLimits{TokensPerMinute: new(int64(1))},
		Overrides: map[string]authority.AdmissionLimits{"caller": {DailyCostLimit: new("1")}},
	}
	if !lookup(budgeted).Hit() {
		t.Fatal("token-only replay applied a replaced default or a cost budget")
	}
	budgeted.KeyID = "cache-miss"
	state, initFailure := s.Initialize(&budgeted)
	if initFailure != nil || state == nil {
		t.Fatal(initFailure)
	}
	if _, failure := s.Admit(t.Context(), state, &budgeted, budgeted.Authority.LimitsFor(budgeted.Named.Slug), quota.KeyRequest{TTL: time.Minute}, nil); failure == nil || failure.Code != "distributed_limits_unavailable" || state.Hit() {
		t.Fatal("miss skipped the end-user budget", failure)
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

func TestExactCacheNamespaceIsolation(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	store, req := exactCacheRequest(t, &now)
	s := New(store)

	lookup := func(x Request) *State {
		t.Helper()
		c, e := s.Initialize(&x)
		if e != nil || c == nil {
			t.Fatal(c, e)
		}
		if _, failure := s.Admit(t.Context(), c, &x, x.Authority.LimitsFor(x.Named.Slug), quota.KeyRequest{}, nil); failure != nil {
			t.Fatal(failure)
		}
		return c
	}

	fact := events.AttemptFact{
		Class:              events.ClassSuccess,
		TargetID:           "t",
		ProviderID:         "p",
		ProviderRevisionID: "rev",
		UpstreamModel:      "upstream",
		Usage:              &wire.Usage{InputTokens: 8, OutputTokens: 4},
		UsageComplete:      true,
	}

	// Store under default (no namespace), tenant-a, and Tenant-A (case-sensitive).
	baseMiss := lookup(req)
	s.Store(baseMiss, "generation", []events.AttemptFact{fact}, &wire.Completion{Body: []byte("default-reply")}, nil, 200)

	tenantA := req
	tenantA.Directives = "namespace=tenant-a"
	if got := lookup(tenantA); got.Hit() {
		t.Fatal("namespaced request hit un-namespaced entry")
	}
	missA := lookup(tenantA)
	s.Store(missA, "generation", []events.AttemptFact{fact}, &wire.Completion{Body: []byte("tenant-a-reply")}, nil, 200)

	tenantUpperA := req
	tenantUpperA.Directives = "namespace=Tenant-A"
	if got := lookup(tenantUpperA); got.Hit() {
		t.Fatal("case-distinct namespace collided with tenant-a")
	}
	missUpperA := lookup(tenantUpperA)
	s.Store(missUpperA, "generation", []events.AttemptFact{fact}, &wire.Completion{Body: []byte("Tenant-A-reply")}, nil, 200)

	tenantB := req
	tenantB.Directives = "namespace=tenant-b"
	if got := lookup(tenantB); got.Hit() {
		t.Fatal("distinct namespace hit another namespace's entry")
	}

	// Verify each namespace replays its own entry.
	if got := lookup(req); !got.Hit() || string(got.Completion().Body) != "default-reply" {
		t.Fatalf("default replay: hit=%v completion=%v", got.Hit(), got.Completion())
	}
	if got := lookup(tenantA); !got.Hit() || string(got.Completion().Body) != "tenant-a-reply" {
		t.Fatalf("tenant-a replay: hit=%v completion=%v", got.Hit(), got.Completion())
	}
	if got := lookup(tenantUpperA); !got.Hit() || string(got.Completion().Body) != "Tenant-A-reply" {
		t.Fatalf("Tenant-A replay: hit=%v completion=%v", got.Hit(), got.Completion())
	}

	// Namespace must never widen isolation across key scope.
	otherKey := tenantA
	otherKey.KeyID = "other-key"
	if got := lookup(otherKey); got.Hit() {
		t.Fatal("shared namespace widened access across key scope")
	}

	// Invalid namespace returns 400 invalid_cache_control both with and without route cache policy.
	bad := req
	bad.Directives = "namespace=bad value"
	if _, failure := s.Initialize(&bad); failure == nil || failure.Status != http.StatusBadRequest || failure.Code != "invalid_cache_control" {
		t.Fatalf("invalid namespace with cache policy: got %+v, want 400 invalid_cache_control", failure)
	}
	noPolicy := bad
	routeNoCache := *req.Route
	routeNoCache.Cache = nil
	noPolicy.Route = &routeNoCache
	if _, failure := s.Initialize(&noPolicy); failure == nil || failure.Status != http.StatusBadRequest || failure.Code != "invalid_cache_control" {
		t.Fatalf("invalid namespace without cache policy: got %+v, want 400 invalid_cache_control", failure)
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

func TestSemanticInput(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		raw          string
		invalidDoc   bool
		multiturn    bool
		wantOK       bool
		wantQuery    string
		wantSettings string
	}{
		{
			name:         "scalar_input",
			raw:          `{"temperature":0.2,"input":"hello\nworld","model":"gpt-4o"}`,
			wantOK:       true,
			wantQuery:    "hello\nworld",
			wantSettings: `{"input":"","model":"gpt-4o","temperature":0.2}`,
		},
		{
			name:   "scalar_input_empty",
			raw:    `{"input":""}`,
			wantOK: false,
		},
		{
			name:   "scalar_input_null",
			raw:    `{"input":null}`,
			wantOK: false,
		},
		{
			name:         "messages_string_content",
			raw:          `{"messages":[{"role":"system","content":"be brief"},{"role":"developer","content":"follow rules"},{"role":"user","content":"explain Go"}]}`,
			wantOK:       true,
			wantQuery:    "explain Go",
			wantSettings: `{"messages":[{"content":"be brief","role":"system"},{"content":"follow rules","role":"developer"},{"content":"","role":"user"}]}`,
		},
		{
			name:         "input_array_single_block_input_text",
			raw:          `{"input":[{"role":"user","content":[{"type":"input_text","text":"summarize this"}]}]}`,
			wantOK:       true,
			wantQuery:    "summarize this",
			wantSettings: `{"input":[{"content":[{"text":"","type":"input_text"}],"role":"user"}]}`,
		},
		{
			name:         "messages_single_block_text",
			raw:          `{"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`,
			wantOK:       true,
			wantQuery:    "hello",
			wantSettings: `{"messages":[{"content":[{"text":"","type":"text"}],"role":"user"}]}`,
		},
		{
			name:         "messages_single_block_absent_type",
			raw:          `{"messages":[{"role":"user","content":[{"text":"hello"}]}]}`,
			wantOK:       true,
			wantQuery:    "hello",
			wantSettings: `{"messages":[{"content":[{"text":""}],"role":"user"}]}`,
		},
		{
			name:         "contents_parts_string",
			raw:          `{"contents":[{"role":"user","parts":"hello gemini"}]}`,
			wantOK:       true,
			wantQuery:    "hello gemini",
			wantSettings: `{"contents":[{"parts":"","role":"user"}]}`,
		},
		{
			name:         "contents_parts_single_block_absent_type",
			raw:          `{"contents":[{"role":"user","parts":[{"text":"hello gemini"}]}]}`,
			wantOK:       true,
			wantQuery:    "hello gemini",
			wantSettings: `{"contents":[{"parts":[{"text":""}],"role":"user"}]}`,
		},
		{
			name:   "priority_messages_over_input_even_when_null",
			raw:    `{"messages":null,"input":"hello"}`,
			wantOK: false,
		},
		{
			name:   "priority_input_over_contents_even_when_null",
			raw:    `{"input":null,"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`,
			wantOK: false,
		},
		{
			name:   "multiturn_rejected_when_disabled",
			raw:    `{"messages":[{"role":"user","content":"first"},{"role":"assistant","content":"reply"},{"role":"user","content":"second"}]}`,
			wantOK: false,
		},
		{
			name:         "multiturn_allowed_when_enabled",
			raw:          `{"messages":[{"role":"user","content":"first"},{"role":"assistant","content":"reply"},{"role":"user","content":"second"}]}`,
			multiturn:    true,
			wantOK:       true,
			wantQuery:    "second",
			wantSettings: `{"messages":[{"content":"first","role":"user"},{"content":"reply","role":"assistant"},{"content":"","role":"user"}]}`,
		},
		{
			name:   "tools_rejected_when_not_multiturn",
			raw:    `{"tools":[],"messages":[{"role":"user","content":"hello"}]}`,
			wantOK: false,
		},
		{
			name:   "tools_null_rejected_when_not_multiturn",
			raw:    `{"tools":null,"messages":[{"role":"user","content":"hello"}]}`,
			wantOK: false,
		},
		{
			name:   "functions_rejected_when_not_multiturn",
			raw:    `{"functions":[],"messages":[{"role":"user","content":"hello"}]}`,
			wantOK: false,
		},
		{
			name:   "functions_null_rejected_when_not_multiturn",
			raw:    `{"functions":null,"messages":[{"role":"user","content":"hello"}]}`,
			wantOK: false,
		},
		{
			name:         "tools_and_functions_allowed_when_multiturn",
			raw:          `{"tools":null,"functions":[],"messages":[{"role":"user","content":"hello"}]}`,
			multiturn:    true,
			wantOK:       true,
			wantQuery:    "hello",
			wantSettings: `{"functions":[],"messages":[{"content":"","role":"user"}],"tools":null}`,
		},
		{
			name:       "invalid_document",
			invalidDoc: true,
			wantOK:     false,
		},
		{
			name:   "non_object_root_array",
			raw:    `[{"role":"user","content":"hello"}]`,
			wantOK: false,
		},
		{
			name:   "non_object_root_null",
			raw:    `null`,
			wantOK: false,
		},
		{
			name:   "missing_conversation_field",
			raw:    `{"model":"gpt-4o"}`,
			wantOK: false,
		},
		{
			name:   "empty_messages_array",
			raw:    `{"messages":[]}`,
			wantOK: false,
		},
		{
			name:   "non_final_message_not_object_single_turn",
			raw:    `{"messages":[123,{"role":"user","content":"hello"}]}`,
			wantOK: false,
		},
		{
			name:      "non_final_message_not_object_multiturn",
			raw:       `{"messages":["bad",{"role":"user","content":"hello"}]}`,
			multiturn: true,
			wantOK:    false,
		},
		{
			name:      "non_final_message_null_multiturn",
			raw:       `{"messages":[null,{"role":"user","content":"hello"}]}`,
			multiturn: true,
			wantOK:    false,
		},
		{
			name:   "final_message_not_object",
			raw:    `{"messages":["hello"]}`,
			wantOK: false,
		},
		{
			name:   "final_role_not_user",
			raw:    `{"messages":[{"role":"assistant","content":"hello"}]}`,
			wantOK: false,
		},
		{
			name:   "content_null",
			raw:    `{"messages":[{"role":"user","content":null}]}`,
			wantOK: false,
		},
		{
			name:   "content_empty_string",
			raw:    `{"messages":[{"role":"user","content":""}]}`,
			wantOK: false,
		},
		{
			name:   "parts_null",
			raw:    `{"contents":[{"role":"user","parts":null}]}`,
			wantOK: false,
		},
		{
			name:   "blocks_empty",
			raw:    `{"messages":[{"role":"user","content":[]}]}`,
			wantOK: false,
		},
		{
			name:   "blocks_multiple",
			raw:    `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}]}`,
			wantOK: false,
		},
		{
			name:   "block_not_object",
			raw:    `{"messages":[{"role":"user","content":["hello"]}]}`,
			wantOK: false,
		},
		{
			name:   "block_type_null",
			raw:    `{"messages":[{"role":"user","content":[{"type":null,"text":"hello"}]}]}`,
			wantOK: false,
		},
		{
			name:   "block_type_empty",
			raw:    `{"messages":[{"role":"user","content":[{"type":"","text":"hello"}]}]}`,
			wantOK: false,
		},
		{
			name:   "block_type_image",
			raw:    `{"messages":[{"role":"user","content":[{"type":"image","text":"hello"}]}]}`,
			wantOK: false,
		},
		{
			name:   "block_text_null",
			raw:    `{"messages":[{"role":"user","content":[{"type":"text","text":null}]}]}`,
			wantOK: false,
		},
		{
			name:   "block_text_empty",
			raw:    `{"messages":[{"role":"user","content":[{"type":"text","text":""}]}]}`,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var doc oif.Document
			if !tc.invalidDoc {
				doc = document(t, tc.raw)
			}
			settings, query, ok := semanticInput(doc, tc.multiturn)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (settings=%q, query=%q)", ok, tc.wantOK, settings, query)
			}
			if !tc.wantOK {
				return
			}
			if query != tc.wantQuery {
				t.Fatalf("query = %q, want %q", query, tc.wantQuery)
			}
			if string(settings) != tc.wantSettings {
				t.Fatalf("settings = %s, want %s", settings, tc.wantSettings)
			}
		})
	}
}

func referenceSemanticInput(t *testing.T, doc oif.Document, multiturn bool) ([]byte, string, bool) {
	t.Helper()
	var root map[string]json.RawMessage
	if json.Unmarshal(doc.Bytes(), &root) != nil {
		return nil, "", false
	}
	if !multiturn {
		if _, ok := root["tools"]; ok {
			return nil, "", false
		}
		if _, ok := root["functions"]; ok {
			return nil, "", false
		}
	}
	field := "messages"
	if _, ok := root[field]; !ok {
		field = "input"
		if _, ok := root[field]; !ok {
			field = "contents"
		}
	}
	var scalar string
	if field == "input" && json.Unmarshal(root[field], &scalar) == nil && scalar != "" {
		root[field] = json.RawMessage(`""`)
		raw, err := json.Marshal(root)
		if err != nil {
			t.Fatal(err)
		}
		d, err := oif.ParseJSON(raw, doc.Limits())
		if err != nil {
			return nil, "", false
		}
		return canonical.Encode(d.Root()), scalar, true
	}
	var messages []map[string]json.RawMessage
	if json.Unmarshal(root[field], &messages) != nil || len(messages) == 0 {
		return nil, "", false
	}
	if !multiturn {
		for _, message := range messages[:len(messages)-1] {
			if role := string(message["role"]); role != `"system"` && role != `"developer"` {
				return nil, "", false
			}
		}
	}
	last := messages[len(messages)-1]
	if string(last["role"]) != `"user"` {
		return nil, "", false
	}
	var text string
	contentField := "content"
	if field == "contents" {
		contentField = "parts"
	}
	if json.Unmarshal(last[contentField], &text) != nil {
		var blocks []map[string]json.RawMessage
		if json.Unmarshal(last[contentField], &blocks) != nil || len(blocks) != 1 {
			return nil, "", false
		}
		kind := string(blocks[0]["type"])
		if kind != "" && kind != `"text"` && kind != `"input_text"` || json.Unmarshal(blocks[0]["text"], &text) != nil {
			return nil, "", false
		}
		blocks[0]["text"] = json.RawMessage(`""`)
		last[contentField], _ = json.Marshal(blocks)
	} else {
		last[contentField] = json.RawMessage(`""`)
	}
	if text == "" {
		return nil, "", false
	}
	root[field], _ = json.Marshal(messages)
	raw, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	ctxDoc, err := oif.ParseJSON(raw, doc.Limits())
	if err != nil {
		return nil, "", false
	}
	return canonical.Encode(ctxDoc.Root()), text, true
}

func TestSemanticInputMatchesReferenceCanonicalOutput(t *testing.T) {
	t.Parallel()

	payloads := []struct {
		name      string
		raw       string
		multiturn bool
	}{
		{
			name: "scalar_input_with_numbers_and_escapes",
			raw:  `{"z":1.00,"temperature":1e+0,"input":"hello \"world\" <tag> & \u00e9","a":9007199254740993}`,
		},
		{
			name: "chat_messages_string_content",
			raw:  `{"temperature":0.50,"messages":[{"content":"system prompt","role":"system"},{"content":"dev prompt","role":"developer"},{"content":"user prompt\nwith newline","role":"user"}],"model":"gpt-4o"}`,
		},
		{
			name: "chat_messages_single_block_text",
			raw:  `{"model":"gpt-4o","messages":[{"role":"user","content":[{"text":"block query","type":"text"}]}]}`,
		},
		{
			name: "responses_input_array_input_text",
			raw:  `{"model":"gpt-4o","input":[{"role":"user","content":[{"type":"input_text","text":"responses query"}]}]}`,
		},
		{
			name: "gemini_contents_parts_string",
			raw:  `{"generationConfig":{"temperature":0.0},"contents":[{"role":"user","parts":"gemini scalar"}]}`,
		},
		{
			name: "gemini_contents_parts_block",
			raw:  `{"generationConfig":{"temperature":0.0},"contents":[{"role":"user","parts":[{"text":"gemini block"}]}]}`,
		},
		{
			name:      "multiturn_with_tools_and_duplicate_text",
			raw:       `{"tools":[{"type":"function","function":{"name":"f"}}],"messages":[{"role":"user","content":"same"},{"role":"assistant","content":"ok"},{"role":"user","content":[{"type":"text","text":"same"}]}]}`,
			multiturn: true,
		},
	}

	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := document(t, tc.raw)
			gotSettings, gotQuery, gotOK := semanticInput(doc, tc.multiturn)
			wantSettings, wantQuery, wantOK := referenceSemanticInput(t, doc, tc.multiturn)
			if gotOK != wantOK || !gotOK {
				t.Fatalf("ok = %v, want %v", gotOK, wantOK)
			}
			if gotQuery != wantQuery {
				t.Fatalf("query = %q, want %q", gotQuery, wantQuery)
			}
			if !bytes.Equal(gotSettings, wantSettings) {
				t.Fatalf("settings mismatch:\n got: %s\nwant: %s", gotSettings, wantSettings)
			}
		})
	}
}

// exhaustedBudgetStore denies every cost hold and records each granted RPM limit.
type exhaustedBudgetStore struct{ rpm []string }

func (s *exhaustedBudgetStore) Do(_ context.Context, a ...string) (any, error) {
	if !strings.HasSuffix(a[3], ":rate") {
		return []any{int64(1), int64(0), string(limits.DimensionDailyCost), int64(2000), int64(1), int64(1)}, nil
	}
	s.rpm = append(s.rpm, a[5])
	return []any{int64(2), int64(1), "ok", int64(0), int64(1), int64(0)}, nil
}

func (s *exhaustedBudgetStore) Pipeline(ctx context.Context, cmds ...[]string) ([]any, error) {
	replies := make([]any, len(cmds))
	for i, cmd := range cmds {
		reply, err := s.Do(ctx, cmd...)
		if err != nil {
			return nil, err
		}
		replies[i] = reply
	}
	return replies, nil
}

func TestCacheMissThrottlesExhaustedAttributionBudget(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	store, req := exactCacheRequest(t, &now)
	req.Authority.ProjectID = new("11111111-1111-4111-8111-111111111111")
	// A semantic miss would dispatch an embedding ahead of the throttled RPM.
	req.Route.Cache = &cachepolicy.Policy{Mode: "semantic", TTLSeconds: 60, EmbeddingRoute: "embed"}
	req.Snapshot = (&routing.Snapshot{
		Providers: map[string]routing.Provider{"p": {ID: "p", RevisionID: "rev"}},
		Routes:    map[string]routing.Route{"embed": {ID: "embed", Slug: "embed", ProjectID: req.Authority.ProjectID}},
	}).ReadOnly()
	req.Authority.Policy.Scopes = []string{"inference"}
	req.Embed = func(context.Context, *routing.Route, authority.Authority, []byte) ([]byte, events.AttemptFact, error) {
		t.Error("embedding dispatched before the throttled rate admission")
		return nil, events.AttemptFact{}, context.Canceled
	}
	req.Authority.Attribution = map[string]string{"feature": "batch"}
	req.Authority.ProjectAttributionBudgets = authority.AttributionBudgets{"feature": {"batch": {
		DailyCostLimit: new("50"), RequestsPerMinute: new(int64(120)), EnforcementMode: "throttle", ThrottlePercent: new(25),
	}}}
	rates := &exhaustedBudgetStore{}
	runner, err := scripts.NewRunner(rates, "quota")
	if err != nil {
		t.Fatal(err)
	}
	adm := quota.NewAdmission(admission.NewDurable(runner, nil), nil, nil, slog.New(slog.DiscardHandler))
	s := New(store)
	state, failure := s.Initialize(&req)
	if failure != nil || state == nil {
		t.Fatal(state, failure)
	}
	key := quota.KeyRequest{TTL: time.Minute, Cost: quota.CostReservation{Amount: "1", Charge: "1", RequestID: "22222222-2222-4222-8222-222222222222"}}
	if _, failure := s.Admit(t.Context(), state, &req, req.Authority.LimitsFor(req.Named.Slug), key, adm); failure != nil {
		t.Fatal(failure)
	}
	if !slices.Equal(rates.rpm, []string{"30"}) {
		t.Fatalf("RPM reservations = %v, want one at the throttled limit", rates.rpm)
	}
}

func exactCacheRequest(t testing.TB, now *time.Time) (*cache.Store, Request) {
	t.Helper()
	ring, err := secrets.ParseRingWithUnwrapper(t.Context(), fmt.Appendf(nil, `{"active_version":1,"keys":[{"version":1,"key":%q}]}`, strings.Repeat("01", 32)), nil)
	if err != nil {
		t.Fatal(err)
	}

	store := &cache.Store{
		Client:       memoryCache{},
		Keys:         ring,
		Auth:         secrets.NewAuthKey([]byte(strings.Repeat("k", 32)), "test"),
		Installation: "test",
		Now:          func() time.Time { return *now },
	}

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
	return store, req
}

func BenchmarkCacheAdmission(b *testing.B) {
	for _, size := range []int{1, 10000} {
		b.Run(fmt.Sprintf("unrelated_%d", size), func(b *testing.B) {
			now := time.Unix(1000, 0)
			store, x := exactCacheRequest(b, &now)
			service := New(store)
			routes := make(authority.RouteLimits, size)
			overrides := make(map[string]authority.AdmissionLimits, size)
			policy := authority.AdmissionLimits{TokensPerMinute: new(int64(10)), DailyCostLimit: new("1"), MaxConcurrency: new(int64(1))}
			for i := range size {
				name := fmt.Sprint(i)
				routes[name] = policy
				overrides[name] = policy
			}
			x.Authority.EndUserDigest = "caller"
			x.Authority.Policy.RouteLimits = routes
			x.Authority.Policy.EndUserPolicy = &authority.EndUserPolicy{Overrides: overrides}
			req := quota.KeyRequest{Tokens: 20, TTL: time.Minute}
			b.ReportAllocs()
			for b.Loop() {
				state, e := service.Initialize(&x)
				if e != nil || state == nil {
					b.Fatal(e)
				}
				if _, failure := service.Admit(b.Context(), state, &x, x.Authority.LimitsFor(x.Named.Slug), req, nil); failure != nil || state.Observe().Result != "miss" {
					b.Fatal(failure, state.Observe())
				}
			}
		})
	}
}

func BenchmarkSemanticInput(b *testing.B) {
	smallChat := document(b, `{"model":"gpt-4o","temperature":0.2,"messages":[{"role":"system","content":"You are a concise assistant."},{"role":"user","content":"What is the capital of France?"}]}`)
	smallScalar := document(b, `{"model":"gpt-4o","temperature":0.2,"input":"What is the capital of France?"}`)
	largePrompt := document(b, fmt.Sprintf(`{"model":"gpt-4o","temperature":0.2,"messages":[{"role":"user","content":%q}]}`, strings.Repeat("prompt text ", 2048)))

	var turns strings.Builder
	turns.WriteString(`{"model":"gpt-4o","temperature":0.2,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"messages":[`)
	for i := range 20 {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		fmt.Fprintf(&turns, `{"role":%q,"content":%q},`, role, fmt.Sprintf("turn %d: %s", i, strings.Repeat("context history ", 64)))
	}
	fmt.Fprintf(&turns, `{"role":"user","content":[{"type":"text","text":%q}]}]}`, strings.Repeat("final user question ", 256))
	largeMultiturn := document(b, turns.String())

	cases := []struct {
		name      string
		doc       oif.Document
		multiturn bool
	}{
		{name: "small_chat", doc: smallChat, multiturn: false},
		{name: "small_scalar_input", doc: smallScalar, multiturn: false},
		{name: "large_prompt", doc: largePrompt, multiturn: false},
		{name: "large_multiturn", doc: largeMultiturn, multiturn: true},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				settings, query, ok := semanticInput(tc.doc, tc.multiturn)
				if !ok || len(settings) == 0 || query == "" {
					b.Fatal("unexpected semanticInput failure")
				}
			}
		})
	}
}
