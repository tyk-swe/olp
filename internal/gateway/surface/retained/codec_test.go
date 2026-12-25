package retained

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestRetainedGeminiKeyQueryParamDropped(t *testing.T) {
	t.Parallel()
	endpoint := retained.Endpoint{Family: retained.Family{Operation: "context_cache", Surface: "gemini", Kind: "context_cache"}, Action: "list"}
	server := surface{}
	query, failure := server.retainedQuery(t.Context(), &kernel.Run{}, endpoint, nil, url.Values{"key": {"secret"}, "pageSize": {"10"}})
	if failure != nil {
		t.Fatalf("retainedQuery with key: %v", failure)
	}
	if _, forwarded := query["key"]; forwarded {
		t.Fatalf("key forwarded upstream in %v", query)
	}
	if query.Get("pageSize") != "10" {
		t.Fatalf("pageSize = %v, want 10", query)
	}
	openAIEndpoint := retained.Endpoint{Family: retained.Family{Operation: "vector_store", Surface: "openai", Kind: "vector_store"}, Action: "list"}
	if _, failure := server.retainedQuery(t.Context(), &kernel.Run{}, openAIEndpoint, nil, url.Values{"key": {"secret"}}); failure == nil {
		t.Fatal("key accepted on non-Gemini surface")
	}
	request := httptest.NewRequest(http.MethodGet, "/gemini/v1beta/cachedContents?key=secret&pageSize=0", nil)
	var captured *fault.Error
	status := server.listRetainedGeneric(httptest.NewRecorder(), request, &kernel.Run{}, authority.Authority{}, endpoint, func(err *fault.Error) { captured = err })
	if status != 400 || captured == nil || !strings.Contains(captured.Message, "Page size") {
		t.Fatalf("list with key and pageSize=0 = %d %+v, want 400 page size error", status, captured)
	}
}

func TestRetainedQueryScopeAndBounds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind, action, raw string
		valid             bool
	}{
		{"skill", "list", "beta=true&page=a%2Bb&limit=1000&order=desc", true},
		{"skill", "list", "page=", false},
		{"skill", "get", "page=token", false},
		{"skill", "list", "beta=false", false},
		{"vector_store_file", "list", "limit=1&filter=completed&order=asc", true},
		{"vector_store_file", "list", "filter=in_progress|completed", false},
		{"vector_store_file", "list", "filter=completed|failed", false},
		{"vector_store_file", "list", "limit=5&limit=1001", false},
		{"vector_store", "list", "order=random", false},
		{"vector_store", "list", "filter=completed", false},
		{"vector_store", "get", "before=x", false},
		{"context_cache", "patch", "updateMask=ttl,expireTime", true},
		{"context_cache", "patch", "updateMask=ttl,model", false},
		{"context_cache", "list", "updateMask=ttl", false},
	} {
		t.Run(tc.action+"/"+tc.raw, func(t *testing.T) {
			t.Parallel()
			e := retained.Endpoint{Family: retained.Family{Operation: tc.kind, Kind: tc.kind}, Action: tc.action}
			q, err := url.ParseQuery(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			got, failure := (surface{}).retainedQuery(t.Context(), &kernel.Run{}, e, nil, q)
			if tc.valid && (failure != nil || !reflect.DeepEqual(got, q)) || !tc.valid && (failure == nil || failure.Code != "invalid_parameter") {
				t.Fatalf("query %v, failure %v", got, failure)
			}
		})
	}
}

type uploadPart struct{ name, filename, value string }

func multipartBody(t *testing.T, parts ...uploadPart) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for _, part := range parts {
		if part.filename == "" {
			if err := writer.WriteField(part.name, part.value); err != nil {
				t.Fatal(err)
			}
			continue
		}
		file, err := writer.CreateFormFile(part.name, part.filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(part.value)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), writer.FormDataContentType()
}

func TestContainerFileMultipart(t *testing.T) {
	t.Parallel()
	e := retained.Endpoint{Family: retained.Family{Kind: "container_file"}, Action: "create", Method: "POST"}
	s := surface{kernel: Dependencies{Entry: &kernel.Admission{Config: kernel.Config{MaxBodyBytes: 4096}}}}
	file := uploadPart{"file", "data.bin", "\x00\xff"}
	id := uploadPart{"file_id", "", "local"}
	for name, parts := range map[string][]uploadPart{
		"file":              {file},
		"reference":         {id},
		"both":              {file, id},
		"duplicate":         {id, id},
		"empty":             {},
		"invalid field":     {{"other_id", "", "id"}},
		"file as reference": {{"file_id", "id.txt", "local"}},
		"oversize":          {{"file_id", "", strings.Repeat("a", 513)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, ct := multipartBody(t, parts...)
			r := httptest.NewRequest("POST", "/", bytes.NewReader(body))
			r.Header.Set("Content-Type", ct)
			raw, source, contentType, failure := s.readRetainedBody(r, e)
			if name != "file" && name != "reference" {
				if failure == nil || failure.Status != 400 {
					t.Fatalf("invalid parts returned %v", failure)
				}
				return
			}
			if failure != nil || contentType != ct || !bytes.Equal(raw, body) {
				t.Fatalf("multipart changed or refused %v", failure)
			}
			if name == "file" {
				if source.Valid() {
					t.Fatal("binary interpreted as reference")
				}
				return
			}
			if ids := retainedFileIDs(source.Root()); !reflect.DeepEqual(ids, []string{"local"}) {
				t.Fatalf("references %v", ids)
			}
			encoded, typ, err := encodeRetainedRequestBody(e, retainedDoc(t, `{"file_id":"bound"}`), ct)
			if err != nil {
				t.Fatal(err)
			}
			upstream := httptest.NewRequest("POST", "/", bytes.NewReader(encoded))
			upstream.Header.Set("Content-Type", typ)
			_, bound, _, bad := s.readRetainedBody(upstream, e)
			if bad != nil || !reflect.DeepEqual(retainedFileIDs(bound.Root()), []string{"bound"}) {
				t.Fatalf("rebound request %s %v", encoded, bad)
			}
		})
	}
}

type digestInput struct{}

func (digestInput) Digest(_ secrets.DigestPurpose, value string) []byte { return []byte(value) }
func TestRetainedSubmissionEquivalence(t *testing.T) {
	t.Parallel()
	service := &resourcehttp.Service{Service: pinned.New(nil, nil, nil, nil, digestInput{}, nil, nil, 0)}
	e := retained.Endpoint{Family: retained.Family{Operation: "skill", Kind: "skill"}}
	digest := func(body []byte, ct string) string {
		t.Helper()
		got, failure := bodyDigest(service, e, "route", body, ct)
		if failure != nil {
			t.Fatal(failure)
		}
		return string(got)
	}
	if digest([]byte(`{"a":1,"b":2}`), "application/json") != digest([]byte(`{ "b":2, "a":1 }`), "application/json") {
		t.Error("JSON formatting changed submission identity")
	}
	a, b := uploadPart{"title", "", "x"}, uploadPart{"version", "", "1"}
	one, two := uploadPart{"files[]", "a", "first"}, uploadPart{"files[]", "b", "second"}
	original := digest(multipartBody(t, a, one, b, two))
	if original != digest(multipartBody(t, b, a, one, two)) {
		t.Error("multipart boundary or metadata order changed submission identity")
	}
	if original == digest(multipartBody(t, a, two, b, one)) ||
		original == digest(multipartBody(t, a, one, b, uploadPart{"files[]", "b", "changed"})) {
		t.Error("file order or content lost from submission identity")
	}
}

func testRetainedPinAndRoute() (*kernel.Pin, *routing.Route) {
	pin := &kernel.Pin{Binding: pinned.Binding{
		Model: "gpt-5",
		Provider: routing.Provider{
			ID:         "provider-1",
			RevisionID: "provider-rev-1",
			Identity:   config.Identity[string]{Kind: "openai", Endpoint: "https://generativelanguage.googleapis.com"},
		},
		Target: routing.Target{ID: "target-1"},
		Slot:   routing.Slot{ID: "slot-1"},
	}}
	route := &routing.Route{Slug: "team-route", RevisionID: "route-rev-1"}
	return pin, route
}

func testRetainedResource(kind, localID, upstreamID string) *resources.Resource {
	return &resources.Resource{
		ID:                 localID,
		Kind:               kind,
		RouteSlug:          "team-route",
		RouteRevisionID:    "route-rev-1",
		ProviderID:         "provider-1",
		ProviderRevisionID: "provider-rev-1",
		TargetID:           "target-1",
		SlotID:             "slot-1",
		UpstreamID:         upstreamID,
		State:              "ready",
		Metadata:           json.RawMessage(`{}`),
	}
}

func TestRetainedReferencedResourcesAndRewriteReuseCache(t *testing.T) {
	t.Parallel()

	pin, route := testRetainedPinAndRoute()
	file1 := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789c01"))
	file2 := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789c02"))
	strictFile1 := resources.LocalID(resources.KindStrictFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789c03"))

	resByLocal := map[string]*resources.Resource{
		file1:       testRetainedResource(resources.KindFile, file1, "up-file-1"),
		file2:       testRetainedResource(resources.KindFile, file2, "up-file-2"),
		strictFile1: testRetainedResource(resources.KindStrictFile, strictFile1, "up-strict-1"),
	}
	strictDoc := &refs.DurableDocument{Version: resources.DurableContractVersion, Binding: "gpt-5"}

	var getManyCalls, durableBatchCalls int
	var getManyLookups []resources.LocalLookup
	var durableIDs []string
	var admittedIDs []string

	s := surface{
		refStoreGetMany: func(_ context.Context, _ string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
			getManyCalls++
			getManyLookups = append(getManyLookups, lookups...)
			out := make([]*resources.Resource, len(lookups))
			errs := make([]error, len(lookups))
			for i, l := range lookups {
				if r, ok := resByLocal[l.LocalID]; ok && r.Kind == l.Kind {
					out[i] = r
				} else {
					errs[i] = resources.ErrNotFound
				}
			}
			return out, errs, nil
		},
		refReadDurableBatch: func(_ context.Context, kind, _ string, ids []string) (map[string]refs.DurableRead, error) {
			durableBatchCalls++
			if kind != resources.KindStrictFile {
				t.Fatalf("durable batch kind = %q, want %q", kind, resources.KindStrictFile)
			}
			durableIDs = append(durableIDs, ids...)
			out := make(map[string]refs.DurableRead, len(ids))
			for _, id := range ids {
				if r, ok := resByLocal[id]; ok {
					out[id] = refs.DurableRead{Resource: r, Document: strictDoc}
				} else {
					out[id] = refs.DurableRead{Err: resources.ErrNotFound}
				}
			}
			return out, nil
		},
		refAdmit: func(_ context.Context, _ *kernel.Run, _ authority.Authority, kind string, ref resolvedReference) *fault.Error {
			admittedIDs = append(admittedIDs, ref.resource.ID)
			if kind == resources.KindFile && ref.resource.Kind == resources.KindStrictFile && ref.durableContract != strictDoc {
				t.Fatalf("expected strict durableContract for %s", ref.resource.ID)
			}
			return nil
		},
	}

	endpoint := retained.Endpoint{Family: retained.Family{Operation: "vector_store", Surface: "openai", Kind: "vector_store"}, Action: "create"}
	// 3 unique files, 5 total occurrences (duplicate file1 and strictFile1).
	doc := retainedDoc(t, fmt.Sprintf(`{"name":"docs","file_ids":[%q,%q,%q,%q,%q]}`, file1, strictFile1, file2, file1, strictFile1))
	cache := newRequestRefCache()
	run := &kernel.Run{}

	// Pass 1: pin selection reference resolution.
	referenced, err := s.referencedResources(t.Context(), run, doc, endpoint, cache)
	if err != nil {
		t.Fatalf("referencedResources failed: %v", err)
	}
	if len(referenced) != 3 || referenced[0].ID != file1 || referenced[1].ID != strictFile1 || referenced[2].ID != file2 {
		t.Fatalf("referenced = %+v, want [%s, %s, %s]", referenced, file1, strictFile1, file2)
	}
	if getManyCalls != 1 || durableBatchCalls != 1 {
		t.Fatalf("pass 1 calls: getMany=%d durableBatch=%d, want (1, 1)", getManyCalls, durableBatchCalls)
	}
	if len(getManyLookups) != 2 || len(durableIDs) != 1 {
		t.Fatalf("pass 1 dedup: standard=%d strict=%d, want (2, 1)", len(getManyLookups), len(durableIDs))
	}

	// Pass 2: rewrite must reuse cache with zero additional store or contract calls.
	rewritten, err := s.rewriteRetainedRequest(t.Context(), run, authority.Authority{}, pin, route, doc, endpoint, cache)
	if err != nil {
		t.Fatalf("rewriteRetainedRequest failed: %v", err)
	}
	if getManyCalls != 1 || durableBatchCalls != 1 {
		t.Fatalf("pass 2 triggered extra lookups: getMany=%d durableBatch=%d, want (1, 1)", getManyCalls, durableBatchCalls)
	}
	wantAdmitted := []string{file1, strictFile1, file2, file1, strictFile1}
	if !reflect.DeepEqual(admittedIDs, wantAdmitted) {
		t.Fatalf("admitted order = %v, want %v", admittedIDs, wantAdmitted)
	}
	var payload struct {
		FileIDs []string `json:"file_ids"`
	}
	if err := json.Unmarshal(rewritten.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal rewritten: %v", err)
	}
	wantFiles := []string{"up-file-1", "up-strict-1", "up-file-2", "up-file-1", "up-strict-1"}
	if !reflect.DeepEqual(payload.FileIDs, wantFiles) {
		t.Fatalf("rewritten file_ids = %v, want %v", payload.FileIDs, wantFiles)
	}
}

func TestRetainedWorkRequestCompactionReusesCache(t *testing.T) {
	t.Parallel()

	pin, route := testRetainedPinAndRoute()
	prevResp := resources.LocalID(resources.KindResponse, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789d00"))
	file1 := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789d01"))
	file2 := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789d02"))
	strictFile := resources.LocalID(resources.KindStrictFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789d03"))

	resByLocal := map[string]*resources.Resource{
		prevResp:   testRetainedResource(resources.KindResponse, prevResp, "resp_up_0"),
		file1:      testRetainedResource(resources.KindFile, file1, "file_up_1"),
		file2:      testRetainedResource(resources.KindFile, file2, "file_up_2"),
		strictFile: testRetainedResource(resources.KindStrictFile, strictFile, "strict_up_3"),
	}
	strictDoc := &refs.DurableDocument{Version: resources.DurableContractVersion, Binding: "gpt-5"}

	var getManyCalls, durableBatchCalls int
	s := surface{
		refStoreGetMany: func(_ context.Context, _ string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
			getManyCalls++
			out := make([]*resources.Resource, len(lookups))
			errs := make([]error, len(lookups))
			for i, l := range lookups {
				if r, ok := resByLocal[l.LocalID]; ok && r.Kind == l.Kind {
					out[i] = r
				} else {
					errs[i] = resources.ErrNotFound
				}
			}
			return out, errs, nil
		},
		refReadDurableBatch: func(_ context.Context, _, _ string, ids []string) (map[string]refs.DurableRead, error) {
			durableBatchCalls++
			out := make(map[string]refs.DurableRead, len(ids))
			for _, id := range ids {
				if r, ok := resByLocal[id]; ok {
					out[id] = refs.DurableRead{Resource: r, Document: strictDoc}
				} else {
					out[id] = refs.DurableRead{Err: resources.ErrNotFound}
				}
			}
			return out, nil
		},
		refAdmit: func(_ context.Context, _ *kernel.Run, _ authority.Authority, _ string, _ resolvedReference) *fault.Error {
			return nil
		},
	}

	raw := fmt.Sprintf(`{
		"model": "team-route",
		"previous_response_id": %q,
		"input": [
			{"type": "input_file", "file_id": %q},
			{"type": "input_file", "file_id": %q},
			{"type": "input_file", "file_id": %q},
			{"type": "input_file", "file_id": %q}
		]
	}`, prevResp, file1, strictFile, file2, file1)
	req := retainedWorkRequest{
		server:   s,
		r:        httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil),
		x:        &kernel.Run{},
		work:     retainedWork{operation: "generation", path: "responses/compact"},
		source:   retainedDoc(t, raw),
		refCache: newRequestRefCache(),
	}

	referenced, failure := req.referenced()
	if failure != nil {
		t.Fatalf("referenced failed: %+v", failure)
	}
	if len(referenced) != 4 || referenced[0].ID != prevResp || referenced[1].ID != file1 || referenced[2].ID != strictFile || referenced[3].ID != file2 {
		t.Fatalf("unexpected referenced list: %+v", referenced)
	}
	if getManyCalls != 1 || durableBatchCalls != 1 {
		t.Fatalf("pass 1 calls: getMany=%d durableBatch=%d, want (1, 1)", getManyCalls, durableBatchCalls)
	}

	rewritten, failure := req.rewrite(retainedWorkTarget{pin: pin, route: route})
	if failure != nil {
		t.Fatalf("rewrite failed: %+v", failure)
	}
	if getManyCalls != 1 || durableBatchCalls != 1 {
		t.Fatalf("pass 2 triggered extra lookups: getMany=%d durableBatch=%d, want (1, 1)", getManyCalls, durableBatchCalls)
	}
	var payload struct {
		PreviousResponseID string `json:"previous_response_id"`
		Input              []struct {
			FileID string `json:"file_id"`
		} `json:"input"`
	}
	if err := json.Unmarshal(rewritten, &payload); err != nil {
		t.Fatalf("unmarshal rewritten: %v", err)
	}
	if payload.PreviousResponseID != "resp_up_0" {
		t.Fatalf("previous_response_id = %q, want resp_up_0", payload.PreviousResponseID)
	}
	wantInput := []string{"file_up_1", "strict_up_3", "file_up_2", "file_up_1"}
	if len(payload.Input) != len(wantInput) {
		t.Fatalf("input len = %d, want %d", len(payload.Input), len(wantInput))
	}
	for i, want := range wantInput {
		if payload.Input[i].FileID != want {
			t.Fatalf("input[%d].file_id = %q, want %q", i, payload.Input[i].FileID, want)
		}
	}
}

func TestRetainedGeminiFileBatchLookupAndInvalidID(t *testing.T) {
	t.Parallel()

	pin, route := testRetainedPinAndRoute()
	geminiLocal := resources.LocalID(resources.KindGeminiFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789e01"))
	geminiRes := testRetainedResource(resources.KindGeminiFile, geminiLocal, "up-gem-1")
	geminiRes.Metadata = json.RawMessage(`{"name":"files/up-gem-1","uri":"https://generativelanguage.googleapis.com/v1beta/files/up-gem-1"}`)

	var getManyCalls int
	var gotLookups []resources.LocalLookup
	s := surface{
		refStoreGetMany: func(_ context.Context, _ string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
			getManyCalls++
			gotLookups = append(gotLookups, lookups...)
			return []*resources.Resource{geminiRes}, []error{nil}, nil
		},
		refAdmit: func(_ context.Context, _ *kernel.Run, _ authority.Authority, _ string, _ resolvedReference) *fault.Error {
			return nil
		},
	}

	endpoint := retained.Endpoint{Family: retained.Family{Operation: "context_cache", Surface: "gemini", Kind: "context_cache"}, Action: "create"}
	doc := retainedDoc(t, `{"model":"team-route","contents":[{"parts":[{"fileData":{"fileUri":"files/`+geminiLocal+`"}}]}]}`)
	cache := newRequestRefCache()
	rewritten, err := s.rewriteRetainedRequest(t.Context(), &kernel.Run{}, authority.Authority{}, pin, route, doc, endpoint, cache)
	if err != nil {
		t.Fatalf("rewriteRetainedRequest failed: %v", err)
	}
	if getManyCalls != 1 || !reflect.DeepEqual(gotLookups, []resources.LocalLookup{{Kind: resources.KindGeminiFile, LocalID: geminiLocal}}) {
		t.Fatalf("calls=%d lookups=%+v", getManyCalls, gotLookups)
	}
	if !strings.Contains(rewritten.Raw(), "https://generativelanguage.googleapis.com/v1beta/files/up-gem-1") {
		t.Fatalf("rewritten body did not contain upstream Gemini URI: %s", rewritten.Raw())
	}

	// Malformed Gemini file URI must fail without hitting store.
	getManyCalls = 0
	badDoc := retainedDoc(t, `{"model":"team-route","contents":[{"parts":[{"fileData":{"fileUri":"https://evil.example/not-valid?q=1"}}]}]}`)
	if _, err := s.referencedResources(t.Context(), &kernel.Run{}, badDoc, endpoint, newRequestRefCache()); err == nil {
		t.Fatal("expected error for malformed Gemini file URI")
	}
	if getManyCalls != 0 {
		t.Fatalf("malformed Gemini file URI hit store %d times, want 0", getManyCalls)
	}
}

func BenchmarkRetainedReferenceResolution500Files(b *testing.B) {
	const (
		uniqueFiles  = 500
		simulatedRTT = 100 * time.Microsecond
	)
	pin, route := testRetainedPinAndRoute()
	endpoint := retained.Endpoint{Family: retained.Family{Operation: "vector_store", Surface: "openai", Kind: "vector_store"}, Action: "create"}

	ids := make([]string, uniqueFiles)
	resByLocal := make(map[string]*resources.Resource, uniqueFiles)
	for i := range uniqueFiles {
		u := uuid.MustParse(fmt.Sprintf("0195b6e8-4f20-7c10-a91b-%012x", i+1))
		local := resources.LocalID(resources.KindFile, u)
		ids[i] = local
		resByLocal[local] = testRetainedResource(resources.KindFile, local, fmt.Sprintf("file-up-%d", i))
	}
	// 500 unique files + 100 duplicate occurrences (M = 600).
	allIDs := make([]string, 0, uniqueFiles+100)
	allIDs = append(allIDs, ids...)
	allIDs = append(allIDs, ids[:100]...)
	rawBytes, err := json.Marshal(map[string]any{"name": "bench-store", "file_ids": allIDs})
	if err != nil {
		b.Fatal(err)
	}
	doc, err := oif.ParseJSON(rawBytes, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		b.Fatal(err)
	}
	run := &kernel.Run{}
	auth := authority.Authority{}

	b.Run("sequential", func(b *testing.B) {
		var totalQueries int64
		lookupOne := func(id string) (*resources.Resource, error) {
			totalQueries++
			time.Sleep(simulatedRTT)
			r, ok := resByLocal[id]
			if !ok {
				return nil, resources.ErrNotFound
			}
			return r, nil
		}
		for b.Loop() {
			// Pass 1: N sequential lookups (deduplicated).
			seen := make(map[string]bool, uniqueFiles)
			_, err := retained.Rewrite(doc, requestRefsForSource(endpoint, doc), func(_, id string) (string, error) {
				if seen[id] {
					return id, nil
				}
				seen[id] = true
				if _, err := lookupOne(id); err != nil {
					return "", err
				}
				return id, nil
			})
			if err != nil {
				b.Fatal(err)
			}
			// Pass 2: M sequential lookups (no cache reuse).
			_, err = retained.Rewrite(doc, requestRefsForSource(endpoint, doc), func(_, id string) (string, error) {
				r, err := lookupOne(id)
				if err != nil {
					return "", err
				}
				return r.UpstreamID, nil
			})
			if err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(totalQueries)/float64(b.N), "queries/op")
	})

	b.Run("batched", func(b *testing.B) {
		var totalQueries int64
		s := surface{
			refStoreGetMany: func(_ context.Context, _ string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
				totalQueries++
				time.Sleep(simulatedRTT)
				out := make([]*resources.Resource, len(lookups))
				errs := make([]error, len(lookups))
				for i, l := range lookups {
					if r, ok := resByLocal[l.LocalID]; ok && r.Kind == l.Kind {
						out[i] = r
					} else {
						errs[i] = resources.ErrNotFound
					}
				}
				return out, errs, nil
			},
			refAdmit: func(_ context.Context, _ *kernel.Run, _ authority.Authority, _ string, _ resolvedReference) *fault.Error {
				return nil
			},
		}
		for b.Loop() {
			cache := newRequestRefCache()
			if _, err := s.referencedResources(b.Context(), run, doc, endpoint, cache); err != nil {
				b.Fatal(err)
			}
			if _, err := s.rewriteRetainedRequest(b.Context(), run, auth, pin, route, doc, endpoint, cache); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(totalQueries)/float64(b.N), "queries/op")
	})
}
