package gateway_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/contracts/duplex"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/surface/anthropic"
	"github.com/tyk-swe/olp/internal/gateway/surface/bedrock"
	"github.com/tyk-swe/olp/internal/gateway/surface/gemini"
	"github.com/tyk-swe/olp/internal/gateway/surface/native"
	"github.com/tyk-swe/olp/internal/gateway/surface/openai"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestMultiSegmentModelCatalogAndInferenceRouting(t *testing.T) {
	t.Parallel()

	h := newSurfaceHarness(t, false)
	h.republish(func(snapshot *routing.Snapshot, a, _ routing.Provider) {
		a.Capabilities = append(a.Capabilities,
			routing.Capability{Model: modelA, Operation: "generation", Surface: "gemini", Mode: "unary"},
			routing.Capability{Model: modelA, Operation: "generation", Surface: "bedrock", Mode: "unary"},
			routing.Capability{Model: "gemini-2.5-pro", Operation: "generation", Surface: "openai", Mode: "unary"},
			routing.Capability{Model: "gemini-2.5-pro", Operation: "generation", Surface: "gemini", Mode: "unary"},
			routing.Capability{Model: "claude-3-5-sonnet", Operation: "generation", Surface: "openai", Mode: "unary"},
			routing.Capability{Model: "claude-3-5-sonnet", Operation: "generation", Surface: "bedrock", Mode: "unary"},
		)
		snapshot.Providers[a.ID] = a
		now := time.Now()
		for _, slug := range []string{
			"openai/*",
			"anthropic/*",
			"gemini/*",
			"bedrock/*",
			"team/nested/model-v1",
		} {
			rid := uuid.NewString()
			tid := uuid.NewString()
			providerModel := modelA
			if strings.HasSuffix(slug, "/*") {
				providerModel = "*"
			}
			snapshot.Routes[slug] = routing.Route{
				ID: rid, Slug: slug, Operations: []string{"generation"}, OverallTimeout: 5000,
				MaxAttempts: 1, RoutingID: rid, RevisionID: uuid.NewString(), Revision: 1,
				PublishedAt: now, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets: []routing.Target{{ID: tid, ProviderID: a.ID, ProviderModel: providerModel, Priority: 0, Weight: 1, Timeout: 2000, RoutingID: tid}},
			}
		}
	})

	// 1. Catalog GET across OpenAI, Anthropic, and Gemini for single-segment,
	// slash-containing, multi-slash, and percent-encoded slugs.
	catalogCases := []struct {
		name     string
		path     string
		wantID   string
		isGemini bool
	}{
		{"openai single", "/v1/models/" + routeSlug, routeSlug, false},
		{"openai slash", "/v1/models/openai/gpt-4o", "openai/gpt-4o", false},
		{"openai encoded slash", "/v1/models/openai%2Fgpt-4o", "openai/gpt-4o", false},
		{"openai multi-slash", "/v1/models/team/nested/model-v1", "team/nested/model-v1", false},
		{"anthropic slash", "/anthropic/v1/models/anthropic/claude-sonnet-4-6", "anthropic/claude-sonnet-4-6", false},
		{"anthropic encoded slash", "/anthropic/v1/models/anthropic%2Fclaude-sonnet-4-6", "anthropic/claude-sonnet-4-6", false},
		{"anthropic multi-slash", "/anthropic/v1/models/team/nested/model-v1", "team/nested/model-v1", false},
		{"gemini v1 slash", "/gemini/v1/models/gemini/gemini-2.5-pro", "models/gemini/gemini-2.5-pro", true},
		{"gemini v1beta slash", "/gemini/v1beta/models/gemini/gemini-2.5-pro", "models/gemini/gemini-2.5-pro", true},
		{"gemini v1beta encoded slash", "/gemini/v1beta/models/gemini%2Fgemini-2.5-pro", "models/gemini/gemini-2.5-pro", true},
		{"gemini v1beta multi-slash", "/gemini/v1beta/models/team/nested/model-v1", "models/team/nested/model-v1", true},
	}
	for _, tc := range catalogCases {
		resp := h.do(t.Context(), http.MethodGet, tc.path, readKey, nil, nil)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		<-h.returned
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s (%s): status = %d, body = %s", tc.name, tc.path, resp.StatusCode, body)
		}
		if tc.isGemini {
			var got struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(body, &got); err != nil || got.Name != tc.wantID {
				t.Fatalf("%s: got %q (err %v), want %q", tc.name, got.Name, err, tc.wantID)
			}
			continue
		}
		var got struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &got); err != nil || got.ID != tc.wantID {
			t.Fatalf("%s: got %q (err %v), want %q", tc.name, got.ID, err, tc.wantID)
		}
	}

	// 2. End-to-end POST inference through http.ServeMux for slash-containing slugs
	// on Gemini and Bedrock Converse.
	geminiBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	for _, path := range []string{
		"/gemini/v1/models/gemini/gemini-2.5-pro:generateContent",
		"/gemini/v1beta/models/gemini/gemini-2.5-pro:generateContent",
		"/gemini/v1beta/models/gemini%2Fgemini-2.5-pro:generateContent",
		"/gemini/v1beta/models/team/nested/model-v1:generateContent",
	} {
		resp := h.do(t.Context(), http.MethodPost, path, fullKey, geminiBody, nil)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		<-h.returned
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s: status = %d, body = %s", path, resp.StatusCode, body)
		}
	}

	bedrockBody := []byte(`{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`)
	for _, tc := range []struct {
		path      string
		wantRoute string
	}{
		{"/bedrock/model/bedrock/claude-3-5-sonnet/converse", "bedrock/*"},
		{"/bedrock/model/bedrock%2Fclaude-3-5-sonnet/converse", "bedrock/*"},
		{"/bedrock/model/team/nested/model-v1/converse", "team/nested/model-v1"},
	} {
		before := len(h.sink.envs)
		resp := h.do(t.Context(), http.MethodPost, tc.path, fullKey, bedrockBody, nil)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		<-h.returned
		if resp.StatusCode == http.StatusNotFound {
			t.Fatalf("POST %s returned 404 (body = %s); expected route %q to match", tc.path, body, tc.wantRoute)
		}
		if len(h.sink.envs) <= before {
			t.Fatalf("POST %s emitted no terminal envelope", tc.path)
		}
		got := h.sink.envs[len(h.sink.envs)-1]
		if got.Surface != "bedrock" || got.Route != tc.wantRoute {
			t.Fatalf("POST %s envelope = (surface=%q, route=%q), want (bedrock, %q)", tc.path, got.Surface, got.Route, tc.wantRoute)
		}
	}

	// 3. Unknown operations, malformed slugs, and unknown endpoints return 404
	// in each surface's format.
	notFoundCases := []struct {
		method string
		path   string
		substr string
	}{
		{http.MethodGet, "/v1/models/", "Unknown endpoint"},
		{http.MethodGet, "/v1/models/openai%2F..%2Fsecret", "Unknown endpoint"},
		{http.MethodGet, "/v1/models/openai%2F%2Fgpt-4o", "Unknown endpoint"},
		{http.MethodGet, "/v1/models/openai/gpt-4o/", "Unknown endpoint"},
		{http.MethodGet, "/anthropic/v1/models/anthropic%2F..%2Fsecret", "Unknown endpoint"},
		{http.MethodGet, "/anthropic/v1/unknown", "Unknown endpoint"},
		{http.MethodGet, "/gemini/v1beta/models/gemini%2F..%2Fsecret", "Unknown endpoint"},
		{http.MethodGet, "/gemini/v1beta/unknown", "Unknown endpoint"},
		{http.MethodPost, "/gemini/v1beta/models/gemini/gemini-2.5-pro:unknownOp", "Unknown Gemini operation"},
		{http.MethodPost, "/gemini/v1/models/gemini/gemini-2.5-pro:unknownOp", "Unknown Gemini operation"},
		{http.MethodPost, "/gemini/v1beta/models/gemini%2F..%2Fsecret:generateContent", "Unknown Gemini operation"},
		{http.MethodPost, "/bedrock/model/bedrock/claude-3-5-sonnet/unknown", "Unknown endpoint"},
		{http.MethodPost, "/bedrock/model/converse", "Unknown endpoint"},
		{http.MethodGet, "/bedrock/unknown", "Unknown endpoint"},
		{http.MethodPost, "/native/mistral-ocr/models/team%2F..%2Fsecret", "Unknown endpoint"},
		{http.MethodGet, "/native/" + duplex.BedrockRealtime + "/sessions/team%2F..%2Fsecret", "Unknown endpoint"},
	}
	for _, tc := range notFoundCases {
		resp := h.do(t.Context(), tc.method, tc.path, fullKey, nil, nil)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		<-h.returned
		if strings.HasPrefix(tc.path, "/bedrock/") && resp.Header.Get("X-Amzn-Errortype") == "" {
			t.Fatalf("%s %s: missing Bedrock exception header, body = %s", tc.method, tc.path, body)
		}
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), tc.substr) {
			t.Fatalf("%s %s: status = %d, body = %s, want 404 containing %q", tc.method, tc.path, resp.StatusCode, body, tc.substr)
		}
	}

	// Malformed Bedrock model slug with a valid operation returns 400 invalid_value.
	for _, path := range []string{
		"/bedrock/model/bedrock%2F..%2Fsecret/converse",
		"/bedrock/model/bedrock%2F%2Fclaude/invoke",
	} {
		resp := h.do(t.Context(), http.MethodPost, path, fullKey, nil, nil)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		<-h.returned
		var failure struct {
			Code string `json:"code"`
		}
		if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("X-Amzn-Errortype") == "" ||
			json.Unmarshal(body, &failure) != nil || failure.Code != "invalid_value" {
			t.Fatalf("POST %s: status = %d, headers = %v, body = %s, want Bedrock 400 invalid_value", path, resp.StatusCode, resp.Header, body)
		}
	}

	// 4. OPTIONS CORS preflight succeeds on all five surfaces.
	for _, path := range []string{
		"/v1/models/openai/gpt-4o",
		"/anthropic/v1/models/anthropic/claude-sonnet-4-6",
		"/gemini/v1/models/gemini/gemini-2.5-pro",
		"/gemini/v1beta/models/gemini/gemini-2.5-pro:generateContent",
		"/bedrock/model/bedrock/claude-3-5-sonnet/converse",
		"/native/mistral-ocr/models/team/nested/model-v1",
	} {
		resp := h.do(t.Context(), http.MethodOptions, path, "", nil, nil)
		_ = resp.Body.Close()
		<-h.returned
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("OPTIONS %s: status = %d, want 204", path, resp.StatusCode)
		}
	}
}

func TestAllSurfacesDispatchActionsAndOperationsOnOneMux(t *testing.T) {
	t.Parallel()

	k := kernel.New(kernel.Options{
		Runtime: &surfaceRuntime{},
		Egress:  &egress.Policy{},
		Log:     slog.New(slog.DiscardHandler),
		Getenv:  func(string) string { return "" },
	}, kernel.Config{MaxInFlight: 4})
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })
	resStore := resources.New(nil)
	catalog := models.New(models.Dependencies{Gate: k.Entry.Gate, Begin: k.Entry.BeginRelease, Now: k.Entry.Now})

	recordInfer := func(family wire.Format, opts kernel.InferenceOptions) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			suffix := ""
			if opts.JSONArray {
				suffix = "|json"
			}
			_, _ = w.Write([]byte(string(family) + "|" + opts.Dialect + "|" + r.PathValue("model") + suffix))
		}
	}

	mux := http.NewServeMux()
	openai.New(openai.Dependencies{Entry: k.Entry, Settle: k.Settle, Retained: k.Retained, Infer: recordInfer}, openai.Stores{}, openai.RetainedHooks{}).Register(mux, catalog, nil)
	anthropic.Register(anthropic.Dependencies{Entry: k.Entry, Settle: k.Settle, Retained: k.Retained, Infer: recordInfer}, nil, mux, catalog, nil, nil)
	gemini.Register(gemini.Dependencies{Entry: k.Entry, Plan: k.Plan, Settle: k.Settle, Retained: k.Retained, Sessions: k.Sessions, Infer: recordInfer}, mux, catalog, gemini.StateDeps{Resources: resStore, Spool: spool})
	bedrock.Register(bedrock.Dependencies{Entry: k.Entry, Plan: k.Plan, Settle: k.Settle, Retained: k.Retained, Infer: recordInfer}, mux, resStore)
	native.Register(native.Dependencies{Entry: k.Entry, Plan: k.Plan, Settle: k.Settle, Retained: k.Retained, Sessions: k.Sessions, Infer: recordInfer}, mux)

	// Verify all Gemini inference actions dispatch with full multi-segment model slug.
	geminiActions := []struct {
		action string
		family wire.Format
		suffix string
	}{
		{"generateContent", wire.Gemini, ""},
		{"streamGenerateContent", wire.GeminiStream, "|json"},
		{"streamGenerateContent?alt=json", wire.GeminiStream, "|json"},
		{"streamGenerateContent?alt=sse", wire.GeminiStream, ""},
		{"countTokens", wire.GeminiCount, ""},
		{"embedContent", wire.GeminiEmbeddings, ""},
		{"batchEmbedContents", wire.GeminiEmbeddingsBatch, ""},
	}
	for _, prefix := range []string{"/gemini/v1", "/gemini/v1beta"} {
		for _, tc := range geminiActions {
			path := prefix + "/models/team/gemini/gemini-2.5-pro:" + tc.action
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
			want := string(tc.family) + "||team/gemini/gemini-2.5-pro" + tc.suffix
			if rec.Code != http.StatusOK || rec.Body.String() != want {
				t.Fatalf("POST %s = (%d, %q), want (200, %q)", path, rec.Code, rec.Body.String(), want)
			}
		}
		for _, badQuery := range []string{"?alt=xml", "?alt=", "?alt=proto", "?alt=sse&alt=json"} {
			path := prefix + "/models/team/gemini/gemini-2.5-pro:streamGenerateContent" + badQuery
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("POST %s = %d (%q), want 400", path, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"status":"INVALID_ARGUMENT"`) {
				t.Fatalf("POST %s expected Gemini INVALID_ARGUMENT error, got %q", path, rec.Body.String())
			}
		}
		// batchGenerateContent routes to states.createBatch (not 404 unknown operation).
		batchPath := prefix + "/models/team/gemini/gemini-2.5-pro:batchGenerateContent"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, batchPath, nil))
		if rec.Code == http.StatusNotFound {
			t.Fatalf("POST %s returned 404; expected batchGenerateContent handler dispatch", batchPath)
		}
	}

	// Verify Bedrock converse and converse-stream dispatch with full multi-segment model slug.
	for _, tc := range []struct {
		path      string
		wantModel string
	}{
		{"/bedrock/model/bedrock/claude-3-5-sonnet/converse", "bedrock/claude-3-5-sonnet"},
		{"/bedrock/model/bedrock/claude-3-5-sonnet/converse-stream", "bedrock/claude-3-5-sonnet"},
		{"/bedrock/model/team/bedrock/us.anthropic.claude-3-5-sonnet-20241022-v2:0/converse", "team/bedrock/us.anthropic.claude-3-5-sonnet-20241022-v2:0"},
		{"/bedrock/model/bedrock%2Fclaude-3-5-sonnet/converse-stream", "bedrock/claude-3-5-sonnet"},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.path, nil))
		want := string(wire.Bedrock) + "||" + tc.wantModel
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Fatalf("POST %s = (%d, %q), want (200, %q)", tc.path, rec.Code, rec.Body.String(), want)
		}
	}

	// Verify Bedrock invoke and invoke-with-response-stream reach the invoke handler
	// (fail auth with 401 rather than 404 unknown endpoint).
	for _, path := range []string{
		"/bedrock/model/bedrock/claude-3-5-sonnet/invoke",
		"/bedrock/model/bedrock/claude-3-5-sonnet/invoke-with-response-stream",
		"/bedrock/model/bedrock%2Fclaude-3-5-sonnet/invoke",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code == http.StatusNotFound {
			t.Fatalf("POST %s returned 404; expected invoke handler dispatch", path)
		}
	}

	// Verify Native POST and GET dispatch with multi-segment slugs.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/native/"+wire.Dialect(wire.CohereChat)+"/models/team/cohere/command-r", nil))
	if want := string(wire.CohereChat) + "||team/cohere/command-r"; rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("native POST = (%d, %q), want (200, %q)", rec.Code, rec.Body.String(), want)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/native/"+duplex.BedrockRealtime+"/sessions/team/bedrock/nova-sonic", nil))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "websocket_upgrade_required") {
		t.Fatalf("native duplex GET = (%d, %q), want 400 websocket_upgrade_required", rec.Code, rec.Body.String())
	}

	// Verify full gateway.Register on a fresh mux does not panic.
	fullMux := http.NewServeMux()
	gateway.Register(k, fullMux, gateway.SurfaceStores{
		ResourceStores: kernel.ResourceStores{Resources: resStore},
		Staging:        spool,
	}, nil, nil)
}
