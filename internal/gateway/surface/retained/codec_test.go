package retained

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/secrets"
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
