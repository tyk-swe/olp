package refs

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func testBindRequest(t *testing.T, family wire.Format, route, raw string) *wire.Request {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 1 << 16})
	if err != nil {
		t.Fatalf("parse request: %v", err)
	}
	req, err := wire.NewRequest(family, route, false, doc)
	if err != nil {
		t.Fatalf("new wire request: %v", err)
	}
	return req
}

func testBindResource(kind, localID, upstreamID, route, slotID, model string, now time.Time) *resources.Resource {
	rev := retained.Revision
	meta, _ := json.Marshal(map[string]any{
		"upstream_model": model,
	})
	exp := now.Add(time.Hour)
	return &resources.Resource{
		ID:                 localID,
		Kind:               kind,
		APIKeyID:           "key-1",
		RouteSlug:          route,
		RouteRevisionID:    "route-rev-1",
		ProviderID:         "provider-1",
		ProviderRevisionID: "provider-rev-1",
		TargetID:           "target-1",
		SlotID:             slotID,
		UpstreamID:         upstreamID,
		State:              "ready",
		Metadata:           meta,
		ExpiresAt:          &exp,
		ContractVersion:    &rev,
	}
}

func testBindTarget(providerKind connectors.Kind, model string) GenerationTarget {
	return GenerationTarget{
		Provider: routing.Provider{
			ID:         "provider-1",
			RevisionID: "provider-rev-1",
			Identity:   config.Identity[string]{Kind: providerKind},
		},
		Model: model,
	}
}

func TestServiceBindBatchesAndDeduplicatesLookups(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	file1 := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789a01"))
	file2 := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789a02"))
	strictFile1 := resources.LocalID(resources.KindStrictFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789a03"))
	vs1 := resources.LocalID("vector_store", uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789a04"))

	// Contains duplicate occurrences of file1, strictFile1, and vs1 across input and tools.
	raw := `{
		"input": [
			{"role": "user", "content": [
				{"type": "input_file", "file_id": "` + file1 + `"},
				{"type": "input_file", "file_id": "` + strictFile1 + `"},
				{"type": "input_file", "file_id": "` + file2 + `"},
				{"type": "input_file", "file_id": "` + file1 + `"},
				{"type": "input_file", "file_id": "` + strictFile1 + `"}
			]}
		],
		"tools": [
			{"type": "file_search", "vector_store_ids": ["` + vs1 + `", "` + vs1 + `"]}
		]
	}`

	resByLocal := map[string]*resources.Resource{
		file1:       testBindResource(resources.KindFile, file1, "up-file-1", "team-route", "slot-1", "gpt-5", now),
		file2:       testBindResource(resources.KindFile, file2, "up-file-2", "team-route", "slot-1", "gpt-5", now),
		strictFile1: testBindResource(resources.KindStrictFile, strictFile1, "up-strict-1", "team-route", "slot-1", "gpt-5", now),
		vs1:         testBindResource("vector_store", vs1, "up-vs-1", "team-route", "slot-1", "gpt-5", now),
	}
	strictDoc := &DurableDocument{Version: resources.DurableContractVersion, Binding: "gpt-5"}

	var getManyCalls int
	var gotStandard []resources.LocalLookup
	var durableBatchCalls int
	var gotStrictIDs []string

	svc := &Service{
		now: func() time.Time { return now },
		getManyFn: func(_ context.Context, owner string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
			getManyCalls++
			if owner != "key-1" {
				t.Fatalf("owner = %q, want key-1", owner)
			}
			gotStandard = append(gotStandard, lookups...)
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
		readDurableBatchFn: func(_ context.Context, kind, owner string, ids []string) (map[string]DurableRead, error) {
			durableBatchCalls++
			if kind != resources.KindStrictFile || owner != "key-1" {
				t.Fatalf("ReadDurableBatch(%q, %q), want (%q, key-1)", kind, owner, resources.KindStrictFile)
			}
			gotStrictIDs = append(gotStrictIDs, ids...)
			out := make(map[string]DurableRead, len(ids))
			for _, id := range ids {
				if r, ok := resByLocal[id]; ok {
					out[id] = DurableRead{Resource: r, Document: strictDoc}
				} else {
					out[id] = DurableRead{Err: resources.ErrNotFound}
				}
			}
			return out, nil
		},
	}

	var authorizedOrder []string
	bindings, failure := svc.Bind(t.Context(), GenerationRequest{
		Parsed:             testBindRequest(t, wire.Responses, "team-route", raw),
		KeyID:              "key-1",
		AllowProviderState: true,
	}, func(_ context.Context, r *resources.Resource, doc *DurableDocument) (GenerationTarget, *fault.Error) {
		authorizedOrder = append(authorizedOrder, r.ID)
		if r.Kind == resources.KindStrictFile && doc != strictDoc {
			t.Fatalf("expected durable document for strict file %s", r.ID)
		}
		return testBindTarget("openai", "gpt-5"), nil
	})
	if failure != nil {
		t.Fatalf("Bind failed: %+v", failure)
	}
	if getManyCalls != 1 {
		t.Fatalf("getManyCalls = %d, want 1", getManyCalls)
	}
	if durableBatchCalls != 1 {
		t.Fatalf("durableBatchCalls = %d, want 1", durableBatchCalls)
	}
	wantStandard := []resources.LocalLookup{
		{Kind: resources.KindFile, LocalID: file1},
		{Kind: resources.KindFile, LocalID: file2},
		{Kind: "vector_store", LocalID: vs1},
	}
	if !reflect.DeepEqual(gotStandard, wantStandard) {
		t.Fatalf("standard lookups = %+v, want %+v", gotStandard, wantStandard)
	}
	if !reflect.DeepEqual(gotStrictIDs, []string{strictFile1}) {
		t.Fatalf("strict file IDs = %+v, want [%s]", gotStrictIDs, strictFile1)
	}
	wantOrder := []string{file1, strictFile1, file2, file1, strictFile1, vs1, vs1}
	if !reflect.DeepEqual(authorizedOrder, wantOrder) {
		t.Fatalf("authorize order = %v, want %v", authorizedOrder, wantOrder)
	}
	resolved := bindings.Resolved()
	if resolved["/input/0/content/0/file_id"] != "up-file-1" ||
		resolved["/input/0/content/1/file_id"] != "up-strict-1" ||
		resolved["/input/0/content/2/file_id"] != "up-file-2" ||
		resolved["/input/0/content/3/file_id"] != "up-file-1" ||
		resolved["/input/0/content/4/file_id"] != "up-strict-1" ||
		resolved["/tools/0/vector_store_ids/0"] != "up-vs-1" ||
		resolved["/tools/0/vector_store_ids/1"] != "up-vs-1" {
		t.Fatalf("unexpected resolved map: %+v", resolved)
	}
}

func TestServiceBindTrimsContextCachePrefix(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cacheLocal := resources.LocalID("context_cache", uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789a09"))
	cacheRes := testBindResource("context_cache", cacheLocal, "cachedContents/up-cache-1", "gemini-route", "slot-1", "gemini-2.5-pro", now)
	cacheRes.Metadata = json.RawMessage(`{"model":"models/gemini-2.5-pro","total_token_count":128,"no_cached_tools":true}`)

	var gotLookups []resources.LocalLookup
	svc := &Service{
		now: func() time.Time { return now },
		getManyFn: func(_ context.Context, _ string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
			gotLookups = append(gotLookups, lookups...)
			return []*resources.Resource{cacheRes}, []error{nil}, nil
		},
	}

	bindings, failure := svc.Bind(t.Context(), GenerationRequest{
		Parsed:             testBindRequest(t, wire.Gemini, "gemini-route", `{"cachedContent":"cachedContents/`+cacheLocal+`","contents":[]}`),
		KeyID:              "key-1",
		AllowProviderState: true,
	}, func(_ context.Context, _ *resources.Resource, _ *DurableDocument) (GenerationTarget, *fault.Error) {
		return testBindTarget("gemini", "gemini-2.5-pro"), nil
	})
	if failure != nil {
		t.Fatalf("Bind failed: %+v", failure)
	}
	wantLookups := []resources.LocalLookup{{Kind: "context_cache", LocalID: cacheLocal}}
	if !reflect.DeepEqual(gotLookups, wantLookups) {
		t.Fatalf("got lookups = %+v, want %+v", gotLookups, wantLookups)
	}
	if bindings.Resolved()["/cachedContent"] != "cachedContents/up-cache-1" || bindings.CacheInput != 128 {
		t.Fatalf("unexpected cache bindings: resolved=%+v cacheInput=%d", bindings.Resolved(), bindings.CacheInput)
	}
}

func TestServiceBindReportsFirstFailingPointerInDocumentOrder(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	validFile := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789b01"))
	missingFile := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789b02"))
	expiredFile := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789b03"))
	unsettledVS := resources.LocalID("vector_store", uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789b04"))
	otherSlotFile := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789b05"))

	expired := testBindResource(resources.KindFile, expiredFile, "up-expired", "team-route", "slot-1", "gpt-5", now)
	past := now.Add(-time.Minute)
	expired.ExpiresAt = &past

	unsettled := testBindResource("vector_store", unsettledVS, "up-vs", "team-route", "slot-1", "gpt-5", now)
	unsettled.State = "submitting"

	resByLocal := map[string]*resources.Resource{
		validFile:     testBindResource(resources.KindFile, validFile, "up-valid", "team-route", "slot-1", "gpt-5", now),
		expiredFile:   expired,
		unsettledVS:   unsettled,
		otherSlotFile: testBindResource(resources.KindFile, otherSlotFile, "up-other-slot", "team-route", "slot-2", "gpt-5", now),
	}

	cases := []struct {
		name        string
		raw         string
		wantCode    string
		wantPointer string
	}{
		{
			name: "missing before expired reports missing pointer",
			raw: `{
				"input": [{"role": "user", "content": [
					{"type": "input_file", "file_id": "` + validFile + `"},
					{"type": "input_file", "file_id": "` + missingFile + `"},
					{"type": "input_file", "file_id": "` + expiredFile + `"}
				]}]
			}`,
			wantCode:    "invalid_resource_reference",
			wantPointer: "/input/0/content/1/file_id",
		},
		{
			name: "expired before unsettled reports expired pointer",
			raw: `{
				"input": [{"role": "user", "content": [
					{"type": "input_file", "file_id": "` + validFile + `"},
					{"type": "input_file", "file_id": "` + expiredFile + `"}
				]}],
				"tools": [{"type": "file_search", "vector_store_ids": ["` + unsettledVS + `"]}]
			}`,
			wantCode:    "invalid_resource_reference",
			wantPointer: "/input/0/content/1/file_id",
		},
		{
			name: "mismatched pin before missing reports affinity pointer",
			raw: `{
				"input": [{"role": "user", "content": [
					{"type": "input_file", "file_id": "` + validFile + `"},
					{"type": "input_file", "file_id": "` + otherSlotFile + `"},
					{"type": "input_file", "file_id": "` + missingFile + `"}
				]}]
			}`,
			wantCode:    "resource_affinity",
			wantPointer: "/input/0/content/1/file_id",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var getManyCalls int
			svc := &Service{
				now: func() time.Time { return now },
				getManyFn: func(_ context.Context, _ string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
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
			}
			_, failure := svc.Bind(t.Context(), GenerationRequest{
				Parsed:             testBindRequest(t, wire.Responses, "team-route", tc.raw),
				KeyID:              "key-1",
				AllowProviderState: true,
			}, func(_ context.Context, _ *resources.Resource, _ *DurableDocument) (GenerationTarget, *fault.Error) {
				return testBindTarget("openai", "gpt-5"), nil
			})
			if getManyCalls != 1 {
				t.Fatalf("getManyCalls = %d, want 1", getManyCalls)
			}
			if failure == nil {
				t.Fatalf("expected failure, got nil")
			}
			if failure.Code != tc.wantCode {
				t.Fatalf("failure.Code = %q, want %q", failure.Code, tc.wantCode)
			}
			if failure.Param == nil || *failure.Param != tc.wantPointer {
				t.Fatalf("failure.Param = %v, want %q", failure.Param, tc.wantPointer)
			}
		})
	}
}

func TestServiceBindRewritesSnakeCaseCachedContent(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cacheLocal := resources.LocalID("context_cache", uuid.MustParse("0195b6e8-4f20-7c10-a91b-123456789a19"))
	cacheRes := testBindResource("context_cache", cacheLocal, "cachedContents/up-cache-snake", "gemini-route", "slot-1", "gemini-2.5-pro", now)
	cacheRes.Metadata = json.RawMessage(`{"model":"models/gemini-2.5-pro","total_token_count":256,"no_cached_tools":true}`)

	var gotLookups []resources.LocalLookup
	svc := &Service{
		now: func() time.Time { return now },
		getManyFn: func(_ context.Context, _ string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
			gotLookups = append(gotLookups, lookups...)
			return []*resources.Resource{cacheRes}, []error{nil}, nil
		},
	}

	bindings, failure := svc.Bind(t.Context(), GenerationRequest{
		Parsed:             testBindRequest(t, wire.Gemini, "gemini-route", `{"cached_content":"cachedContents/`+cacheLocal+`","contents":[]}`),
		KeyID:              "key-1",
		AllowProviderState: true,
	}, func(_ context.Context, _ *resources.Resource, _ *DurableDocument) (GenerationTarget, *fault.Error) {
		return testBindTarget("gemini", "gemini-2.5-pro"), nil
	})
	if failure != nil {
		t.Fatalf("Bind failed: %+v", failure)
	}
	wantLookups := []resources.LocalLookup{{Kind: "context_cache", LocalID: cacheLocal}}
	if !reflect.DeepEqual(gotLookups, wantLookups) {
		t.Fatalf("got lookups = %+v, want %+v", gotLookups, wantLookups)
	}
	if bindings.Resolved()["/cached_content"] != "cachedContents/up-cache-snake" || bindings.CacheInput != 256 {
		t.Fatalf("unexpected cache bindings: resolved=%+v cacheInput=%d", bindings.Resolved(), bindings.CacheInput)
	}
	rewritten, present := bindings.Parsed.OIF().Document().Lookup("/cached_content")
	if text, ok := rewritten.Text(); !present || !ok || text != "cachedContents/up-cache-snake" {
		t.Fatalf("rewritten /cached_content = %q (present=%t, ok=%t), want cachedContents/up-cache-snake", text, present, ok)
	}
	if _, hasCamel := bindings.Parsed.OIF().Document().Lookup("/cachedContent"); hasCamel {
		t.Fatalf("unexpected camelCase /cachedContent key created during rewrite")
	}
}

func TestGeminiInRequestAndBindRejectUnauthorizedAliasesAndNestedRefs(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc := &Service{
		now: func() time.Time { return now },
		getManyFn: func(_ context.Context, _ string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
			return make([]*resources.Resource, len(lookups)), make([]error, len(lookups)), nil
		},
	}

	fileRejectCases := []struct {
		name   string
		family wire.Format
		raw    string
		want   map[string]string
	}{
		{
			name:   "snake_case file_data file_uri",
			family: wire.Gemini,
			raw:    `{"contents":[{"role":"user","parts":[{"file_data":{"file_uri":"files/123"}}]}]}`,
			want:   map[string]string{"/contents/0/parts/0/file_data/file_uri": "files/123"},
		},
		{
			name:   "snake_case system_instruction file_data",
			family: wire.GeminiStream,
			raw:    `{"system_instruction":{"parts":[{"file_data":{"file_uri":"gs://bucket/sys.txt"}}]},"contents":[]}`,
			want:   map[string]string{"/system_instruction/parts/0/file_data/file_uri": "gs://bucket/sys.txt"},
		},
		{
			name:   "nested functionResponse.parts",
			family: wire.Gemini,
			raw:    `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"tool","parts":[{"fileData":{"fileUri":"files/nested-1"}}]}}]}]}`,
			want:   map[string]string{"/contents/0/parts/0/functionResponse/parts/0/fileData/fileUri": "files/nested-1"},
		},
		{
			name:   "nested function_response.parts",
			family: wire.GeminiStream,
			raw:    `{"contents":[{"role":"user","parts":[{"function_response":{"name":"tool","parts":[{"file_data":{"file_uri":"https://generativelanguage.googleapis.com/v1beta/files/nested-2"}}]}}]}]}`,
			want:   map[string]string{"/contents/0/parts/0/function_response/parts/0/file_data/file_uri": "https://generativelanguage.googleapis.com/v1beta/files/nested-2"},
		},
		{
			name:   "malformed URI fails closed",
			family: wire.Gemini,
			raw:    `{"contents":[{"role":"user","parts":[{"file_data":{"file_uri":"://malformed"}}]}]}`,
			want:   map[string]string{"/contents/0/parts/0/file_data/file_uri": "://malformed"},
		},
	}

	for _, tc := range fileRejectCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := testBindRequest(t, tc.family, "gemini-route", tc.raw)
			if got := GeminiFileURIs(req.OIF().Document().Root()); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("GeminiFileURIs = %v, want %v", got, tc.want)
			}
			if _, err := InRequest(req.OIF().Document(), tc.family, false); err == nil {
				t.Fatalf("InRequest(allowProviderState=false) succeeded, want error")
			}
			if _, failure := svc.Bind(t.Context(), GenerationRequest{
				Parsed:             req,
				KeyID:              "key-1",
				AllowProviderState: false,
			}, nil); failure == nil || failure.Code != "invalid_resource_reference" {
				t.Fatalf("Bind(allowProviderState=false) failure = %+v, want invalid_resource_reference", failure)
			}
		})
	}

	t.Run("unauthorized cached_content rejected at Bind", func(t *testing.T) {
		t.Parallel()
		req := testBindRequest(t, wire.Gemini, "gemini-route", `{"cached_content":"cachedContents/abc","contents":[]}`)
		refs, err := InRequest(req.OIF().Document(), wire.Gemini, false)
		if err != nil {
			t.Fatalf("InRequest error = %v", err)
		}
		want := []Reference{{Pointer: "/cached_content", Kind: "context_cache", ID: "cachedContents/abc"}}
		if !reflect.DeepEqual(refs, want) {
			t.Fatalf("InRequest = %+v, want %+v", refs, want)
		}
		if _, failure := svc.Bind(t.Context(), GenerationRequest{
			Parsed:             req,
			KeyID:              "key-1",
			AllowProviderState: false,
		}, nil); failure == nil || failure.Code != "provider_state_forbidden" {
			t.Fatalf("Bind(allowProviderState=false) failure = %+v, want provider_state_forbidden", failure)
		}
	})

	t.Run("both cachedContent and cached_content returned in order", func(t *testing.T) {
		t.Parallel()
		req := testBindRequest(t, wire.Gemini, "gemini-route", `{"cachedContent":"cachedContents/a","cached_content":"cachedContents/b","contents":[]}`)
		refs, err := InRequest(req.OIF().Document(), wire.Gemini, true)
		if err != nil {
			t.Fatalf("InRequest error = %v", err)
		}
		want := []Reference{
			{Pointer: "/cachedContent", Kind: "context_cache", ID: "cachedContents/a"},
			{Pointer: "/cached_content", Kind: "context_cache", ID: "cachedContents/b"},
		}
		if !reflect.DeepEqual(refs, want) {
			t.Fatalf("InRequest = %+v, want %+v", refs, want)
		}
	})
}
