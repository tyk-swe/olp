package anthropic

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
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

func TestValidateBatchRequestEnforcesEnvelopeIDsModelsAndStreaming(t *testing.T) {
	t.Parallel()
	body := `{"requests":[` + batchLine("a", "claude-route") + `,` + batchLine("b", "claude-route") + `],"client_metadata":"allowed"}`
	bound, fileIDs, customIDs, err := validateBatchRequest([]byte(body), "claude-route", "claude-sonnet-4-6", "claude-sonnet-4-6")
	if err != nil {
		t.Fatalf("validateBatchRequest rejected valid batch: %v", err)
	}
	if len(fileIDs) != 0 || len(customIDs) != 2 || customIDs[0] != "a" || customIDs[1] != "b" {
		t.Fatalf("validateBatchRequest = (%v, %v)", fileIDs, customIDs)
	}
	var decoded struct {
		Requests []struct {
			CustomID string `json:"custom_id"`
			Params   struct {
				Model string `json:"model"`
			} `json:"params"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(bound, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Requests) != 2 || decoded.Requests[0].Params.Model != "claude-sonnet-4-6" {
		t.Fatalf("bound batch = %+v", decoded)
	}

	invalidCases := map[string]string{
		"duplicate custom_id": `{"requests":[` + batchLine("a", "claude-route") + `,` + batchLine("a", "claude-route") + `]}`,
		"invalid custom_id":   `{"requests":[` + batchLine("bad id", "claude-route") + `]}`,
		"stream true":         `{"requests":[{"custom_id":"a","params":{"model":"claude-route","stream":true,"messages":[{"role":"user","content":"hi"}],"max_tokens":10}}]}`,
		"mismatched model":    `{"requests":[` + batchLine("a", "other-route") + `]}`,
		"missing params":      `{"requests":[{"custom_id":"a"}]}`,
		"empty requests":      `{"requests":[]}`,
	}
	for name, raw := range invalidCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, _, _, err := validateBatchRequest([]byte(raw), "claude-route", "claude-sonnet-4-6", "claude-sonnet-4-6"); err == nil {
				t.Fatalf("validateBatchRequest accepted invalid batch: %s", name)
			}
		})
	}
}

func TestFileReferencesRewriteOnlyProtocolOwnedSources(t *testing.T) {
	t.Parallel()
	body := `{
		"system":[{"type":"text","text":"sys"}],
		"messages":[
			{"role":"user","content":[
				{"type":"image","source":{"type":"file","file_id":"file-1"}},
				{"type":"document","source":{"type":"file","file_id":"file-2"}},
				{"type":"tool_result","content":[{"type":"image","source":{"type":"file","file_id":"file-3"}}]},
				{"type":"tool_use","input":{"source":{"type":"file","file_id":"should-not-touch"}}}
			]}
		]
	}`
	refs, err := fileReferences([]byte(body))
	if err != nil {
		t.Fatalf("fileReferences failed: %v", err)
	}
	if len(refs) != 3 {
		t.Fatalf("fileReferences = %v, want 3 protocol-owned refs", refs)
	}

	replaced, err := replaceFileReferences([]byte(body), map[string]string{
		"file-1": "upstream-1",
		"file-2": "upstream-2",
		"file-3": "upstream-3",
	})
	if err != nil {
		t.Fatalf("replaceFileReferences failed: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(replaced, &decoded); err != nil {
		t.Fatal(err)
	}
	messages, ok := decoded["messages"].([]any)
	if !ok || len(messages) == 0 {
		t.Fatalf("messages = %T, want non-empty array", decoded["messages"])
	}
	firstMessage, ok := messages[0].(map[string]any)
	if !ok {
		t.Fatalf("first message = %T, want object", messages[0])
	}
	content, ok := firstMessage["content"].([]any)
	if !ok || len(content) < 4 {
		t.Fatalf("content = %T, want at least 4 blocks", firstMessage["content"])
	}
	imageBlock, ok := content[0].(map[string]any)
	if !ok {
		t.Fatalf("image block = %T, want object", content[0])
	}
	imageSource, ok := imageBlock["source"].(map[string]any)
	if !ok || imageSource["file_id"] != "upstream-1" {
		t.Fatal("image source not rewritten")
	}
	toolBlock, ok := content[3].(map[string]any)
	if !ok {
		t.Fatalf("tool block = %T, want object", content[3])
	}
	toolInput, ok := toolBlock["input"].(map[string]any)
	if !ok {
		t.Fatalf("tool input = %T, want object", toolBlock["input"])
	}
	toolSource, ok := toolInput["source"].(map[string]any)
	if !ok || toolSource["file_id"] != "should-not-touch" {
		t.Fatal("tool input JSON was incorrectly rewritten")
	}

	containerUpload := `{"messages":[{"role":"user","content":[{"type":"container_upload","file_id":"x"}]}]}`
	if _, err := fileReferences([]byte(containerUpload)); err == nil {
		t.Fatal("container_upload file reference accepted")
	}
}

func TestProjectBatchRewritesIdentityAndResultsURL(t *testing.T) {
	t.Parallel()
	upstream := `{"id":"msgbatch_up_1","processing_status":"in_progress","results_url":"https://api.anthropic.com/v1/messages/batches/msgbatch_up_1/results"}`
	view, err := projectBatch([]byte(upstream), "local_batch_1", "https://gateway.example", "claude-sonnet-4-6")
	if err != nil {
		t.Fatalf("projectBatch failed: %v", err)
	}
	if view.upstreamID != "msgbatch_up_1" || view.state != "in_progress" {
		t.Fatalf("projectBatch view = %+v", view)
	}
	var projected map[string]any
	if err := json.Unmarshal(view.body, &projected); err != nil {
		t.Fatal(err)
	}
	resultsURL, ok := projected["results_url"].(string)
	if !ok {
		t.Fatalf("results_url = %T, want string", projected["results_url"])
	}
	if projected["id"] != "local_batch_1" || !strings.Contains(resultsURL, "https://gateway.example/anthropic/v1/messages/batches/local_batch_1/results") {
		t.Fatalf("projected batch = %v", projected)
	}
	var metadata map[string]any
	if err := json.Unmarshal(view.metadata, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata["upstream_model"] != "claude-sonnet-4-6" {
		t.Fatalf("metadata upstream_model = %v", metadata["upstream_model"])
	}
}

func TestSameAffinityComparesProviderRevisionTargetSlotAndCredential(t *testing.T) {
	t.Parallel()
	credA := "cred-a"
	credB := "cred-b"
	base := &resources.Resource{
		ProviderID: "prov-1", ProviderRevisionID: "rev-1", TargetID: "target-1", SlotID: "slot-1", CredentialID: &credA,
	}
	same := &resources.Resource{
		ProviderID: "prov-1", ProviderRevisionID: "rev-1", TargetID: "target-1", SlotID: "slot-1", CredentialID: &credA,
	}
	if !sameAffinity([]*resources.Resource{base, same}) {
		t.Fatal("sameAffinity rejected identical resources")
	}
	differentCred := &resources.Resource{
		ProviderID: "prov-1", ProviderRevisionID: "rev-1", TargetID: "target-1", SlotID: "slot-1", CredentialID: &credB,
	}
	if sameAffinity([]*resources.Resource{base, differentCred}) {
		t.Fatal("sameAffinity accepted different credentials")
	}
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

func TestListedResourcesExposeOnlyLocalIdentities(t *testing.T) {
	t.Parallel()
	s := surface{kernel: Dependencies{Entry: &kernel.Admission{}}}
	r := httptest.NewRequest("GET", "https://gateway.test/anthropic/v1/files", nil)
	r.Header.Set("X-Forwarded-Host", "foreign.test")
	meta, _, _ := fileMetadata([]byte(`{"id":"private","filename":"note","size_bytes":12,"internal":"private"}`), "private")
	for _, tc := range []struct {
		kind     string
		metadata json.RawMessage
		url      string
	}{
		{resources.KindAnthropicFile, meta, ""},
		{resources.KindAnthropicBatch, json.RawMessage(`{"id":"private","upstream_model":"private","results_url":"https://private/results"}`), "https://gateway.test/anthropic/v1/messages/batches/local/results"},
		{resources.KindAnthropicBatch, json.RawMessage(`{"results_url":null}`), ""},
	} {
		body, err := s.resourceObject(&resources.Resource{ID: "local", Metadata: tc.metadata}, tc.kind, r)
		var obj struct {
			ID, Type, Filename string
			Size               int             `json:"size_bytes"`
			Results            json.RawMessage `json:"results_url"`
		}
		if err != nil || json.Unmarshal(body, &obj) != nil || obj.ID != "local" || strings.Contains(string(body), "private") {
			t.Fatalf("projection %s %v", body, err)
		}
		if tc.kind == resources.KindAnthropicFile {
			if obj.Type != "file" || obj.Filename != "note" || obj.Size != 12 {
				t.Fatalf("file %s", body)
			}
		} else if tc.url == "" && string(obj.Results) != "null" || tc.url != "" && string(obj.Results) != string(kernel.MustJSON(tc.url)) {
			t.Fatalf("batch %s", body)
		}
	}
	for _, bad := range []string{"null", "[]", "{"} {
		if _, err := s.resourceObject(&resources.Resource{Metadata: json.RawMessage(bad)}, resources.KindAnthropicFile, r); err == nil {
			t.Fatalf("projected %s", bad)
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

func TestBatchFilesMustAllResolveBeforeDispatch(t *testing.T) {
	t.Parallel()
	item := func(id string) string {
		return `{"params":{"model":"local","messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"` + id + `"}}]}]}}`
	}
	body := []byte(`{"requests":[` + item("first") + "," + item("second") + "," + item("first") + "]}")
	refs, err := batchFileReferences(body)
	if err != nil || len(refs) != 2 || refs[0] != "first" || refs[1] != "second" {
		t.Fatalf("batch references %v %v", refs, err)
	}
	files := []*resources.Resource{{ID: "first", UpstreamID: "remote-a"}, {ID: "second", UpstreamID: "remote-b"}}
	if partial, e := bindFiles(body, files[:1]); e == nil || e.Code != "invalid_request" || len(partial) != 0 {
		t.Fatalf("partial binding %s %v", partial, e)
	}
	bound, e := bindFiles(body, files)
	if e != nil || strings.Count(string(bound), `"file_id":"remote-a"`) != 2 || strings.Count(string(bound), `"file_id":"remote-b"`) != 1 {
		t.Fatalf("bound files %s %v", bound, e)
	}
	if model, ok := commonModel(bound); !ok || model != "local" {
		t.Fatalf("batch route %q %t", model, ok)
	}
	if _, ok := commonModel([]byte(strings.Replace(string(body), "local", "other", 1))); ok {
		t.Fatal("inferred a route for mixed models")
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
