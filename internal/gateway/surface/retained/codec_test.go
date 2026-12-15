package retained

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/identity/authority"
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

func TestRetainedUploadRefusesAMultipartBodyCutBeforeItsFinalBoundary(t *testing.T) {
	t.Parallel()
	skill := retained.Endpoint{Family: retained.Family{Operation: "skill"}, Action: "create", Method: http.MethodPost}
	complete := "--frame\r\nContent-Disposition: form-data; name=\"file\"; filename=\"skill.zip\"\r\n\r\ncontent\r\n--frame--\r\n"
	server := surface{kernel: Dependencies{Entry: &kernel.Admission{Config: kernel.Config{MaxBodyBytes: 1 << 20}}}}
	for name, body := range map[string]string{
		"empty":         "",
		"cut in a part": strings.TrimSuffix(complete, "--frame--\r\n"),
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/skills", strings.NewReader(body))
			request.Header.Set("Content-Type", "multipart/form-data; boundary=frame")
			if _, _, _, failure := server.readRetainedBody(request, skill); failure == nil || failure.Status != http.StatusBadRequest || failure.Code != "invalid_request" {
				t.Fatalf("truncated upload = %+v, want 400 invalid_request", failure)
			}
		})
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/skills", strings.NewReader(complete))
	request.Header.Set("Content-Type", "multipart/form-data; boundary=frame")
	if read, _, _, failure := server.readRetainedBody(request, skill); failure != nil || string(read) != complete {
		t.Fatalf("complete upload = %q %+v, want the body back", read, failure)
	}
}

func TestHasItemReferenceAllowsEasyInputMessageWithID(t *testing.T) {
	t.Parallel()
	allowed := []string{
		`{"input":[{"id":"msg_1","role":"user","content":"hello"}]}`,
		`{"items":[{"id":"msg_2","role":"assistant","content":[{"type":"output_text","text":"hi"}]}]}`,
		`{"input":[{"type":"message","id":"msg_3","role":"user","content":"hi"}],"extra":{"id":"nested"}}`,
	}
	for _, body := range allowed {
		doc, err := oif.ParseJSON([]byte(body), oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if hasItemReference(doc.Root()) {
			t.Fatalf("hasItemReference falsely flagged %s", body)
		}
	}
	rejected := []string{
		`{"input":[{"type":"item_reference","id":"item_1"}]}`,
		`{"items":[{"id":"item_2"}]}`,
	}
	for _, body := range rejected {
		doc, err := oif.ParseJSON([]byte(body), oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if !hasItemReference(doc.Root()) {
			t.Fatalf("hasItemReference missed %s", body)
		}
	}
}

func TestRetainedQueryRejectsCompoundFilterValues(t *testing.T) {
	t.Parallel()
	endpoint := retained.Endpoint{Family: retained.Family{Operation: "vector_store", Surface: "openai", Kind: "vector_store_file"}, Action: "list"}
	server := surface{}
	for _, value := range []string{"in_progress|completed", "completed|failed", "|in_progress", "cancelled|"} {
		if _, failure := server.retainedQuery(t.Context(), &kernel.Run{}, endpoint, nil, url.Values{"filter": {value}}); failure == nil {
			t.Errorf("retainedQuery accepted compound filter %q", value)
		}
	}
}
