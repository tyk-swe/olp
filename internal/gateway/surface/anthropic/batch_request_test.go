package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func batchLine(customID, model string) string {
	return `{"custom_id":"` + customID + `","params":{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"max_tokens":10}}`
}

func TestListCursorAndContinuation(t *testing.T) {
	t.Parallel()
	kind := resources.KindAnthropicFile
	id := resources.LocalID(kind, uuid.New())
	next := pinned.RetainedListCursorPrefix + "token"
	for _, tc := range []struct{ query, param string }{
		{"limit=0", "limit"},
		{"limit=1001", "limit"},
		{"limit=1.5", "limit"},
		{"before_id=" + resources.LocalID(resources.KindAnthropicBatch, uuid.New()), "before_id"},
		{"after_id=" + id + "0", "after_id"},
		{"before_id=" + id + "&after_id=" + id, ""},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, e := listCursor(q, kind)
		if e == nil || e.Status != 400 || tc.param != "" && (e.Param == nil || *e.Param != tc.param) {
			t.Fatalf("query %s failure %v", tc.query, e)
		}
	}
	for _, direction := range []string{"before_id", "after_id"} {
		backwards := direction == "before_id"
		for _, anchor := range []string{id, next} {
			limit, before, cursor, e := listCursor(url.Values{direction: {anchor}, "limit": {"1000"}}, kind)
			if e != nil || cursor != anchor || (before != "") != backwards || backwards && before != anchor || limit != 1000 {
				t.Fatalf("cursor %q %q %d %v", before, cursor, limit, e)
			}
		}
		body := listBody([]json.RawMessage{kernel.MustJSON(map[string]string{"id": id})}, []string{id}, next, backwards)
		var page struct {
			First string `json:"first_id"`
			Last  string `json:"last_id"`
			More  bool   `json:"has_more"`
			Data  []struct{ ID string }
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		first, last := id, next
		if backwards {
			first, last = next, id
		}
		if !page.More || page.First != first || page.Last != last || len(page.Data) != 1 || page.Data[0].ID != id {
			t.Fatalf("page %s", body)
		}
	}
}

func TestFilesBetaBoundsAcrossHeaderLines(t *testing.T) {
	t.Parallel()
	line := strings.Repeat("a", 1024)
	for _, suffix := range []string{"", "z", "\r", "\n", "\x00"} {
		second := line + suffix
		if suffix != "" && suffix != "z" {
			second = suffix
		}
		e := validateFilesBeta(http.Header{"Anthropic-Beta": {line, second}})
		if (e == nil) != (suffix == "") || e != nil && (e.Param == nil || *e.Param != "anthropic-beta") {
			t.Fatalf("suffix %q failure %v", suffix, e)
		}
	}
}

func TestBetaHeaders(t *testing.T) {
	t.Parallel()
	exactWithoutFiles := strings.Repeat("a", anthropicBetaMaxBytes)
	exactWithFiles := strings.Repeat("b", anthropicBetaMaxBytes-len(filesBeta)-1)
	overflowWithFiles := strings.Repeat("c", anthropicBetaMaxBytes-len(filesBeta))
	for _, tc := range []struct {
		name     string
		values   []string
		required []string
		want     string
		wantNil  bool
		wantErr  bool
	}{
		{
			name:    "empty header and no required tokens",
			wantNil: true,
		},
		{
			name:    "whitespace and comma only with no required tokens",
			values:  []string{" ,  , "},
			wantNil: true,
		},
		{
			name:     "empty header with files beta required",
			required: []string{filesBeta},
			want:     filesBeta,
		},
		{
			name:   "single header line trimmed and deduplicated",
			values: []string{" prompt-caching-2024-07-31 , extended-cache-ttl-2025-04-11 , prompt-caching-2024-07-31 "},
			want:   "prompt-caching-2024-07-31,extended-cache-ttl-2025-04-11",
		},
		{
			name:     "multi-line header merged with required token in order",
			values:   []string{"beta-one, beta-two", "beta-three, beta-one"},
			required: []string{filesBeta},
			want:     "beta-one,beta-two,beta-three," + filesBeta,
		},
		{
			name:     "duplicate files beta preserved in caller position",
			values:   []string{filesBeta + ", beta-one", "beta-two, " + filesBeta},
			required: []string{filesBeta},
			want:     filesBeta + ",beta-one,beta-two",
		},
		{
			name:   "exact 2048 byte caller header accepted",
			values: []string{exactWithoutFiles},
			want:   exactWithoutFiles,
		},
		{
			name:     "exact 2048 byte merged header with files beta accepted",
			values:   []string{exactWithFiles},
			required: []string{filesBeta},
			want:     exactWithFiles + "," + filesBeta,
		},
		{
			name:     "duplicate files beta at 2048 bytes stays within limit",
			values:   []string{filesBeta + "," + exactWithFiles},
			required: []string{filesBeta},
			want:     filesBeta + "," + exactWithFiles,
		},
		{
			name:     "merged header overflow after appending files beta rejected",
			values:   []string{overflowWithFiles},
			required: []string{filesBeta},
			wantErr:  true,
		},
		{
			name:    "two 1024 byte header lines overflow when comma joined",
			values:  []string{strings.Repeat("a", 1024), strings.Repeat("b", 1024)},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			header := http.Header{}
			for _, v := range tc.values {
				header.Add("Anthropic-Beta", v)
			}
			got, err := betaHeaders(header, tc.required...)
			if tc.wantErr {
				if err == nil || err.Status != http.StatusBadRequest || err.Param == nil || *err.Param != "anthropic-beta" {
					t.Fatalf("betaHeaders error = %v, want 400 on anthropic-beta", err)
				}
				if got != nil {
					t.Fatalf("betaHeaders header = %v on error, want nil", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("betaHeaders unexpected error: %v", err)
			}
			if tc.wantNil {
				if got != nil {
					t.Fatalf("betaHeaders = %v, want nil", got)
				}
				return
			}
			if values := got.Values("Anthropic-Beta"); len(values) != 1 || values[0] != tc.want {
				t.Fatalf("betaHeaders Anthropic-Beta = %v, want [%q]", values, tc.want)
			}
		})
	}
}

type resourceRuntime struct{ kernel.Runtime }

func (resourceRuntime) Release() *release.Release      { return nil }
func (resourceRuntime) RoutingInputs() *signals.Inputs { return nil }
func (resourceRuntime) Authenticate(token string) (*authority.Authority, error) {
	return &authority.Authority{ID: "key", Policy: authority.KeyPolicy{Scopes: []string{"inference"}, AllowProviderState: token == "allowed"}}, nil
}

type deadlineRecorder struct{ *httptest.ResponseRecorder }

func (deadlineRecorder) SetReadDeadline(time.Time) error  { return nil }
func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

func TestAnthropicResourceRefusals(t *testing.T) {
	t.Parallel()
	k := kernel.New(kernel.Options{Runtime: resourceRuntime{}, Log: slog.New(slog.DiscardHandler), Egress: &egress.Policy{}, Getenv: func(string) string { return "" }}, kernel.Config{MaxInFlight: 1, MaxBodyBytes: 4096})
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, k.Services.Log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = spool.Close() }()
	svc := resourcehttp.New(resourcehttp.Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle}, spool, staging.NewAdmission(spool.CapacityBytes()))
	mux := http.NewServeMux()
	Register(Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Infer: k.Inference.InferenceHandler}, svc, mux, &models.Handler{}, &resources.Store{}, spool)
	for _, tc := range []struct {
		method, path, key, beta, body string
		status                        int
		detail                        string
	}{
		{"GET", "files", "denied", "", "", 403, ""},
		{"GET", "files", "allowed", strings.Repeat("x", 2049), "", 400, "Anthropic-Beta"},
		{"POST", "files", "allowed", strings.Repeat("x", 2040), "", 400, "Anthropic-Beta"},
		{"GET", "messages/batches?limit=0", "allowed", "", "", 400, "limit"},
		{"GET", "files?before_id=a&after_id=b", "allowed", "", "", 400, "before_id"},
		{"POST", "files", "allowed", "", "", 400, "X-OLP-Route"},
		{"POST", "messages/batches", "allowed", "", `{"requests":[` + batchLine("a", "one") + "," + batchLine("b", "two") + `]}`, 400, "X-OLP-Route"},
	} {
		req := httptest.NewRequest(tc.method, "/anthropic/v1/"+tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-Api-Key", tc.key)
		req.Header.Set("Content-Type", "application/json")
		if tc.beta != "" {
			req.Header.Set("Anthropic-Beta", tc.beta)
		}
		w := deadlineRecorder{httptest.NewRecorder()}
		mux.ServeHTTP(w, req)
		var resp struct {
			Type  string
			Error struct{ Type, Message string }
		}
		if w.Code != tc.status || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Type != "error" || resp.Error.Type == "" || !strings.Contains(resp.Error.Message, tc.detail) {
			t.Fatalf("%s %s got %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
}

func TestCommonModelFromDoc(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		body      string
		wantModel string
		wantOK    bool
	}{
		{
			name:      "single item",
			body:      `{"requests":[` + batchLine("a", "claude-route") + `]}`,
			wantModel: "claude-route",
			wantOK:    true,
		},
		{
			name:      "multiple matching items with escaped string",
			body:      `{"requests":[` + batchLine("a", `claude\u002droute`) + `,` + batchLine("b", "claude-route") + `]}`,
			wantModel: "claude-route",
			wantOK:    true,
		},
		{
			name:   "mismatched models",
			body:   `{"requests":[` + batchLine("a", "one") + `,` + batchLine("b", "two") + `]}`,
			wantOK: false,
		},
		{
			name:   "empty requests",
			body:   `{"requests":[]}`,
			wantOK: false,
		},
		{
			name:   "non-object root",
			body:   `[]`,
			wantOK: false,
		},
		{
			name:   "missing model",
			body:   `{"requests":[{"custom_id":"a","params":{"messages":[{"role":"user","content":"hi"}],"max_tokens":10}}]}`,
			wantOK: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc, err := oif.ParseJSON([]byte(tc.body), oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(tc.body)})
			if err != nil {
				t.Fatalf("oif.ParseJSON failed: %v", err)
			}
			got, ok := commonModelFromDoc(doc)
			if ok != tc.wantOK || got != tc.wantModel {
				t.Fatalf("commonModelFromDoc = (%q, %v), want (%q, %v)", got, ok, tc.wantModel, tc.wantOK)
			}
		})
	}
}

func TestParseBatchRequestRejections(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		body      string
		routeSlug string
		wantMsg   string
	}{
		{
			name:      "non-object body",
			body:      `[]`,
			routeSlug: "claude-route",
			wantMsg:   "The request body must be a JSON object containing requests.",
		},
		{
			name:      "empty requests array",
			body:      `{"requests":[]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests must contain between 1 and 100000 entries.",
		},
		{
			name:      "non-object entry",
			body:      `{"requests":[123]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0] must be an object containing custom_id and params.",
		},
		{
			name:      "missing params",
			body:      `{"requests":[{"custom_id":"a"}]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0] must contain custom_id and params.",
		},
		{
			name:      "invalid custom_id chars",
			body:      `{"requests":[` + batchLine("bad id!", "claude-route") + `]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0].custom_id is invalid.",
		},
		{
			name:      "non-string custom_id",
			body:      `{"requests":[{"custom_id":42,"params":{"model":"claude-route","messages":[{"role":"user","content":"hi"}],"max_tokens":10}}]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0].custom_id is invalid.",
		},
		{
			name:      "duplicate custom_id",
			body:      `{"requests":[` + batchLine("dup", "claude-route") + `,` + batchLine("dup", "claude-route") + `]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[1].custom_id is duplicated.",
		},
		{
			name:      "params not object",
			body:      `{"requests":[{"custom_id":"a","params":[]}]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0].params must be an object.",
		},
		{
			name:      "stream true unsupported",
			body:      `{"requests":[{"custom_id":"a","params":{"model":"claude-route","stream":true,"messages":[{"role":"user","content":"hi"}],"max_tokens":10}}]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0].params.stream is unsupported.",
		},
		{
			name:      "invalid params missing max_tokens",
			body:      `{"requests":[{"custom_id":"a","params":{"model":"claude-route","messages":[{"role":"user","content":"hi"}]}}]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0].params is invalid.",
		},
		{
			name:      "mismatched common model when routeSlug empty",
			body:      `{"requests":[` + batchLine("a", "one") + `,` + batchLine("b", "two") + `]}`,
			routeSlug: "",
			wantMsg:   "A single common params.model or X-OLP-Route is required.",
		},
		{
			name:      "container_upload rejected",
			body:      `{"requests":[{"custom_id":"a","params":{"model":"claude-route","max_tokens":10,"messages":[{"role":"user","content":[{"type":"container_upload","file_id":"f1"}]}]}}]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0].params contains an invalid file source.",
		},
		{
			name:      "invalid file source extra field",
			body:      `{"requests":[{"custom_id":"a","params":{"model":"claude-route","max_tokens":10,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"f1","extra":true}}]}]}}]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0].params contains an invalid file source.",
		},
		{
			name:      "invalid file source empty file_id",
			body:      `{"requests":[{"custom_id":"a","params":{"model":"claude-route","max_tokens":10,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"file","file_id":""}}]}]}}]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0].params contains an invalid file source.",
		},
		{
			name:      "invalid file source nested in tool_result",
			body:      `{"requests":[{"custom_id":"a","params":{"model":"claude-route","max_tokens":10,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"file","file_id":123}}]}]}]}}]}`,
			routeSlug: "claude-route",
			wantMsg:   "requests[0].params contains an invalid file source.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc, err := oif.ParseJSON([]byte(tc.body), oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(tc.body)})
			if err != nil {
				t.Fatalf("oif.ParseJSON failed: %v", err)
			}
			_, faultErr := parseBatchRequest(doc, tc.routeSlug)
			if faultErr == nil || faultErr.Status != http.StatusBadRequest || faultErr.Message != tc.wantMsg {
				t.Fatalf("parseBatchRequest error = %v, want 400 %q", faultErr, tc.wantMsg)
			}
		})
	}
}

func TestParseBatchRequestVerifyModelsAndSplice(t *testing.T) {
	t.Parallel()
	// Exercises:
	// - top-level unknown field ("extra") stripped in outbound {"requests":...}
	// - messages appearing before system, and model appearing after messages (out-of-order byte spans)
	// - nested tool_result file references, system file references, image & document file references
	// - tool_use application JSON untouched (even with fake file_id and container_upload)
	// - JSON-escaped model and file_id values
	// - JSON-escaped replacement strings with quotes and backslashes
	// - duplicate keys normalized by oif.ParseJSON
	body := `{
		"extra": "must-not-be-forwarded",
		"requests": [
			{
				"extra": "private",
				"custom_id": "req-1",
				"params": {
					"messages": [
						{
							"role": "user",
							"content": [
								{"type": "image", "source": {"type": "file", "file_id": "file\u005f1"}},
								{"type": "tool_use", "id": "tu1", "name": "inspect", "input": {"type": "container_upload", "source": {"type": "file", "file_id": "file_1"}}},
								{"type": "tool_result", "tool_use_id": "tu1", "content": [
									{"type": "document", "source": {"type": "file", "file_id": "file_2"}}
								]}
							]
						}
					],
					"system": [
						{"type": "document", "source": {"type": "file", "file_id": "file_1"}}
					],
					"max_tokens": 64,
					"model": "stale-model",
					"model": "claude\u002droute"
				}
			}
		]
	}`
	doc, err := oif.ParseJSON([]byte(body), oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(body)})
	if err != nil {
		t.Fatalf("oif.ParseJSON failed: %v", err)
	}
	parsed, faultErr := parseBatchRequest(doc, "claude-route")
	if faultErr != nil {
		t.Fatalf("parseBatchRequest failed: %v", faultErr)
	}
	if parsed.itemCount != 1 {
		t.Fatalf("itemCount = %d, want 1", parsed.itemCount)
	}
	if len(parsed.fileIDs) != 2 || parsed.fileIDs[0] != "file_1" || parsed.fileIDs[1] != "file_2" {
		t.Fatalf("fileIDs = %v, want [file_1 file_2]", parsed.fileIDs)
	}
	if err := parsed.verifyModels("claude-route", "claude-3-5-sonnet"); err != nil {
		t.Fatalf("verifyModels failed: %v", err)
	}
	if err := parsed.verifyModels("other-route", "other-model"); err == nil || err.Message != "requests[0].params.model does not match the route." {
		t.Fatalf("verifyModels mismatch = %v", err)
	}

	boundModel := `claude-"upstream"\v1`
	files := []*resources.Resource{
		{ID: "file_1", UpstreamID: `up_"1"\a`},
		{ID: "file_2", UpstreamID: "up_2"},
	}
	spliced, faultErr := parsed.splice(boundModel, files)
	if faultErr != nil {
		t.Fatalf("splice failed: %v", faultErr)
	}

	var out map[string]any
	if err := json.Unmarshal(spliced, &out); err != nil {
		t.Fatalf("spliced output is not valid JSON: %v\n%s", err, spliced)
	}
	if _, hasExtra := out["extra"]; hasExtra {
		t.Fatalf("top-level unknown field was forwarded: %s", spliced)
	}
	if len(out) != 1 {
		t.Fatalf("expected only requests key, got %v", out)
	}
	reqs := out["requests"].([]any)
	item := reqs[0].(map[string]any)
	if len(item) != 2 || item["custom_id"] != "req-1" {
		t.Fatalf("expected only custom_id and params, got %v", item)
	}
	params := item["params"].(map[string]any)
	if params["model"] != boundModel {
		t.Fatalf("params.model = %q, want %q", params["model"], boundModel)
	}
	sysFileID := params["system"].([]any)[0].(map[string]any)["source"].(map[string]any)["file_id"]
	if sysFileID != `up_"1"\a` {
		t.Fatalf("system file_id = %q, want %q", sysFileID, `up_"1"\a`)
	}
	content := params["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if got := content[0].(map[string]any)["source"].(map[string]any)["file_id"]; got != `up_"1"\a` {
		t.Fatalf("image file_id = %q, want %q", got, `up_"1"\a`)
	}
	if got := content[1].(map[string]any)["input"].(map[string]any)["source"].(map[string]any)["file_id"]; got != "file_1" {
		t.Fatalf("tool_use input was modified: got %q, want %q", got, "file_1")
	}
	if got := content[2].(map[string]any)["content"].([]any)[0].(map[string]any)["source"].(map[string]any)["file_id"]; got != "up_2" {
		t.Fatalf("tool_result nested file_id = %q, want %q", got, "up_2")
	}

	// Missing file mapping must fail cleanly.
	if _, err := parsed.splice(boundModel, files[:1]); err == nil || err.Message != "A referenced file could not be bound." {
		t.Fatalf("expected missing file error, got %v", err)
	}
}

func buildBenchBatchPayload(count int, withFiles bool) []byte {
	var b strings.Builder
	b.Grow(count * 240)
	b.WriteString(`{"requests":[`)
	for i := range count {
		if i > 0 {
			b.WriteByte(',')
		}
		if withFiles {
			fmt.Fprintf(&b, `{"custom_id":"req-%d","params":{"model":"claude-route","max_tokens":256,"messages":[{"role":"user","content":[{"type":"text","text":"summarize"},{"type":"document","source":{"type":"file","file_id":"file_%d"}}]}]}}`, i, i%8)
		} else {
			fmt.Fprintf(&b, `{"custom_id":"req-%d","params":{"model":"claude-route","max_tokens":256,"messages":[{"role":"user","content":"hello world %d"}]}}`, i, i)
		}
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func BenchmarkAnthropicBatchPipeline(b *testing.B) {
	files := make([]*resources.Resource, 8)
	for i := range files {
		files[i] = &resources.Resource{
			ID:         fmt.Sprintf("file_%d", i),
			UpstreamID: fmt.Sprintf("file_upstream_%d", i),
		}
	}
	for _, withFiles := range []bool{false, true} {
		mode := "without_files"
		if withFiles {
			mode = "with_files"
		}
		for _, count := range []int{100, 1000, 10000} {
			body := buildBenchBatchPayload(count, withFiles)
			var benchFiles []*resources.Resource
			if withFiles {
				benchFiles = files
			}
			b.Run(fmt.Sprintf("%s/%d", mode, count), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(body)))
				for b.Loop() {
					source, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(body)})
					if err != nil {
						b.Fatal(err)
					}
					route, ok := commonModelFromDoc(source)
					if !ok {
						b.Fatal("commonModelFromDoc failed")
					}
					parsed, faultErr := parseBatchRequest(source, route)
					if faultErr != nil {
						b.Fatal(faultErr)
					}
					if faultErr = parsed.verifyModels(route, "claude-3-5-sonnet-20241022"); faultErr != nil {
						b.Fatal(faultErr)
					}
					out, faultErr := parsed.splice("claude-3-5-sonnet-20241022", benchFiles)
					if faultErr != nil || len(out) == 0 {
						b.Fatalf("splice failed: %v", faultErr)
					}
				}
			})
		}
	}
}

func TestResolveBatchFiles(t *testing.T) {
	t.Parallel()
	if files, err := resolveBatchFiles(t.Context(), nil, "key", "route", nil); err != nil || len(files) != 0 {
		t.Fatalf("no files: %v, %v", files, err)
	}
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"ordered", 0}, {"lookup failure", 404}, {"unknown", 404}, {"wrong route", 404}, {"nil file", 404}, {"different slot", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			ids := []string{"second", "first"}
			getMany := func(ctx context.Context, key string, lookups []resources.LocalLookup) ([]*resources.Resource, []error, error) {
				calls++
				if ctx != t.Context() || key != "key" || len(lookups) != len(ids) {
					t.Fatal("unexpected lookup context, key or count")
				}
				files := make([]*resources.Resource, len(ids))
				errs := make([]error, len(ids))
				for i, lookup := range lookups {
					if lookup.Kind != resources.KindAnthropicFile || lookup.LocalID != ids[i] {
						t.Fatalf("lookup[%d] = %+v", i, lookup)
					}
					files[i] = &resources.Resource{ID: ids[i], RouteSlug: "route", SlotID: "slot"}
				}
				switch tc.name {
				case "lookup failure":
					return nil, nil, resources.ErrNotFound
				case "unknown":
					errs[1] = resources.ErrNotFound
				case "wrong route":
					files[1].RouteSlug = "hidden"
				case "nil file":
					files[1] = nil
				case "different slot":
					files[1].SlotID = "other"
				}
				return files, errs, nil
			}
			files, err := resolveBatchFiles(t.Context(), getMany, "key", "route", ids)
			if calls != 1 {
				t.Fatalf("GetMany called %d times", calls)
			}
			if tc.status != 0 {
				if err == nil || err.Status != tc.status || files != nil {
					t.Fatalf("want status %d, got %v, files %v", tc.status, err, files)
				}
				return
			}
			if err != nil || len(files) != 2 || files[0].ID != "second" || files[1].ID != "first" {
				t.Fatalf("wrong order: %v, %v", files, err)
			}
		})
	}
}
