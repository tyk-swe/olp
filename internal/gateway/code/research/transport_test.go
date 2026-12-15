package research

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
)

func TestResearchUpstreamRequestReplacesGoUserAgent(t *testing.T) {
	t.Parallel()
	researchReq := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/mcp/search", nil)
	researchReq.Header.Set("User-Agent", "Go-http-client/1.1")
	upResearch, err := buildResearchUpstreamRequest(t.Context(), researchReq, "https://api.z.ai/api/mcp/web_search_prime/mcp", []byte(`{}`), http.Header{"Authorization": {"Bearer k"}}, "", "")
	if err != nil {
		t.Fatalf("buildResearchUpstreamRequest: %v", err)
	}
	if ua := upResearch.Header.Get("User-Agent"); ua == "" || strings.HasPrefix(strings.ToLower(ua), "go-http-client") {
		t.Fatalf("research MCP leaked Go User-Agent: %q", ua)
	}
}

func TestCopyResearchUnaryResponseRefusesDroppedNotification(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/mcp/search", nil)
	rec := httptest.NewRecorder()
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/unknown","params":{}}`)),
	}
	refused := false
	initialized := copyResearchUnaryResponse(rec, req, resp, "application/json", researchResponse{method: "tools/list", service: "web_search"}, func() {
		refused = true
		rec.WriteHeader(http.StatusBadGateway)
	})
	if initialized {
		t.Fatal("initialized = true, want false")
	}
	if !refused || rec.Code != http.StatusBadGateway {
		t.Fatalf("refused=%v status=%d, want true and %d (body=%q)", refused, rec.Code, http.StatusBadGateway, rec.Body.String())
	}
}

func TestResearchRPCFiltering(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"capabilities":{"roots":{},"sampling":{}},"clientInfo":{"name":"client"}}}`)
	cleaned, method, err := Request(raw, "search")
	if err != nil ||
		method != "initialize" ||
		!strings.Contains(string(cleaned), `"capabilities":{}`) ||
		!strings.Contains(string(cleaned), `"clientInfo":{"name":"client"}`) {
		t.Fatal(string(cleaned), method, err)
	}
	for _, invalid := range []string{
		`[]`,
		`{"jsonrpc":"2.0","method":"tools/list"}`,
		`{"jsonrpc":"2.0","method":"notifications/progress","id":2}`,
		`{"jsonrpc":"2.0","method":"ping","id":true}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","result":{}}`,
	} {
		if _, _, err := Request([]byte(invalid), "search"); !errors.Is(err, ErrProtocol) {
			t.Fatal(invalid, err)
		}
	}
	call := `{"jsonrpc":"2.0","id":"q","method":"tools/call","params":{"name":"webReader","arguments":{"native":1.00}}}`
	if got, _, err := Request([]byte(call), "reader"); err != nil || string(got) != call {
		t.Fatal(string(got), err)
	}
	if _, _, err := Request([]byte(call), "search"); err == nil {
		t.Fatal("accepted a tool from another service")
	}
	discovery := `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"webReader","inputSchema":{"custom":true}},{"name":"other"}],"nextCursor":"next"}}`
	for _, method := range []string{"tools/list", ""} {
		result, err := Response([]byte(discovery), method, "reader")
		if err != nil ||
			strings.Contains(string(result), "other") ||
			!strings.Contains(string(result), `"inputSchema":{"custom":true}`) ||
			!strings.Contains(string(result), `"nextCursor":"next"`) {
			t.Fatal(string(result), err)
		}
	}
}

const initialization = `{"jsonrpc":"2.0","id":7,"result":{"protocolVersion":"v","serverInfo":{"name":"test","version":"1"},"capabilities":{"tools":{"listChanged":true},"resources":{}}}}`

func TestResearchUnarySessionRequiresMatchingResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id, media, encoding string
		status              int
		keep                bool
	}{
		{"7", "application/json", "", 200, true},
		{`"7"`, "application/json", "", 200, false},
		{"7", "text/plain", "", 502, false},
		{"7", "application/json", "gzip", 502, false},
	} {
		response := &http.Response{
			StatusCode: 200,
			Header: http.Header{
				"Content-Type":     {tc.media},
				"Content-Encoding": {tc.encoding},
				"Retry-After":      {"5"},
				"Set-Cookie":       {"private"},
			},
			Body: io.NopCloser(strings.NewReader(initialization)),
		}
		w := httptest.NewRecorder()
		keep := new(Handler).copyResearchResponse(w, httptest.NewRequest("POST", "/", nil), response, researchResponse{method: "initialize", requestID: json.RawMessage(tc.id)})
		if keep != tc.keep || w.Code != tc.status || w.Header().Get("Set-Cookie") != "" {
			t.Fatal(tc, w.Code, keep, w.Header())
		}
		if keep && (!w.Flushed ||
			w.Header().Get("Cache-Control") != "no-store" ||
			w.Header().Get("Retry-After") != "5" ||
			strings.Contains(w.Body.String(), "resources") ||
			!strings.Contains(w.Body.String(), "listChanged")) {
			t.Fatal(w.Header(), w.Body.String())
		}
	}
}

func TestStreamHandlesPingAndBindsResumeToSession(t *testing.T) {
	t.Parallel()
	stream := `data: {"jsonrpc":"2.0","method":"ping","id":8}

data: {"jsonrpc":"2.0","method":"roots/list","id":9}

id: native
data: ` + initialization + "\n\n"
	w := httptest.NewRecorder()
	w.Header().Set("Mcp-Session-Id", "local")
	response := &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}
	var pings []string
	keep := new(Handler).copyResearchResponse(w, httptest.NewRequest("POST", "/", nil), response, researchResponse{
		method:     "initialize",
		requestID:  json.RawMessage("7"),
		resumeKey:  "key",
		answerPing: func(b []byte) error { pings = append(pings, string(MessageID(b))); return nil },
	})
	if !keep || len(pings) != 1 || pings[0] != "8" || strings.Contains(w.Body.String(), "roots/list") {
		t.Fatal(keep, pings, w.Body.String())
	}
	decoder := sse.NewDecoder(w.Body, MaxEvent)
	frame, err := decoder.NextFrame()
	if err != nil || frame.ID == nil || !Initialized([]byte(frame.Data), json.RawMessage("7")) {
		t.Fatal(frame, err)
	}
	token := *frame.ID
	if got, err := OpenEventID("local", token, "key"); err != nil || got != "native" {
		t.Fatal(got, err)
	}
	for _, tc := range []struct{ session, token, key string }{{"other", token, "key"}, {"local", token, "rotated"}, {"local", "x" + token, "key"}} {
		if got, err := OpenEventID(tc.session, tc.token, tc.key); !errors.Is(err, ErrProtocol) || got != "" {
			t.Fatal(got, err)
		}
	}
	for _, invalid := range []string{"bad\nid", "bad\x00id", strings.Repeat("x", 1025)} {
		if _, err := SealEventID("local", invalid, "key"); !errors.Is(err, ErrProtocol) {
			t.Fatal(err)
		}
	}
}

type sessionLedger struct {
	Ledger
	upstream string
	binding  code.ResearchSessionBinding
	deleted  bool
}

func (l *sessionLedger) CreateResearchSession(_ context.Context, b code.ResearchSessionBinding, upstream string) (string, error) {
	l.binding, l.upstream = b, upstream
	return "local", nil
}

func (l *sessionLedger) ResearchSession(_ context.Context, id string, b code.ResearchSessionBinding) (string, error) {
	if id != "local" || b != l.binding || l.deleted {
		return "", errors.New("unknown session")
	}
	return l.upstream, nil
}

func (l *sessionLedger) DeleteResearchSession(_ context.Context, id, key string) error {
	if id != "local" || key != l.binding.APIKeyID {
		return errors.New("wrong owner")
	}
	l.deleted = true
	return nil
}

func TestSessionAdmissionAndRetirement(t *testing.T) {
	t.Parallel()
	ledger := new(sessionLedger)
	h := New(Dependencies{Ledger: ledger})
	attempt := &researchAttempt{
		binding: code.ResearchSessionBinding{APIKeyID: "caller", AccountID: "account"},
		auth:    code.Authorization{Headers: http.Header{"Authorization": {"key"}}},
	}
	w := httptest.NewRecorder()
	post := httptest.NewRequest("POST", "/", nil)
	if _, _, _, err := h.resolveResearchSession(t.Context(), w, post, researchIngress{method: "tools/list"}, attempt); err == nil {
		t.Fatal("sessionless discovery")
	}
	id, err := h.applyResearchSessionResponse(t.Context(), w, post, researchIngress{method: "initialize"}, attempt, &http.Response{StatusCode: 200}, "")
	if err != nil || id != "local" || w.Header().Get("Mcp-Session-Id") != id || ledger.binding != attempt.binding {
		t.Fatal(id, err)
	}
	in := researchIngress{session: id}
	token, err := SealEventID(id, "cursor", "key")
	if err != nil {
		t.Fatal(err)
	}
	get := httptest.NewRequest("GET", "/", nil)
	get.Header.Set("Last-Event-Id", token)
	cursor, upstream, done, err := h.resolveResearchSession(t.Context(), w, get, in, attempt)
	if err != nil || cursor != "cursor" || upstream != "" || done {
		t.Fatal(cursor, upstream, done, err)
	}
	get.Header.Add("Last-Event-Id", token)
	if _, _, _, err := h.resolveResearchSession(t.Context(), w, get, in, attempt); err == nil {
		t.Fatal("ambiguous resume")
	}
	if _, err := h.applyResearchSessionResponse(t.Context(), w, get, in, attempt, &http.Response{StatusCode: 200, Header: http.Header{"Mcp-Session-Id": {"other"}}}, ""); err == nil {
		t.Fatal("upstream session changed")
	}
	_, _, done, err = h.resolveResearchSession(t.Context(), w, httptest.NewRequest("DELETE", "/", nil), in, attempt)
	if err != nil || !done || w.Code != 204 || !ledger.deleted {
		t.Fatal(done, w.Code, err)
	}
}

func TestResearchAdmissionBeforeDispatch(t *testing.T) {
	t.Parallel()
	h := New(Dependencies{MaxBodyBytes: 1024})
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	for _, tc := range []struct {
		session, media, body string
		status               int
	}{
		{"local", "application/json", initialize, 400},
		{"", "text/plain", initialize, 415},
		{"", "application/json", strings.Repeat("x", 1025), 413},
		{"", "application/json", `{"jsonrpc":"2.0","id":1,"method":"resources/list"}`, 403},
		{"", "application/json", `{"jsonrpc":"2.0","method":"initialize"}`, 400},
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", tc.media)
		body, _, err := h.readResearchBody(httptest.NewRecorder(), r, code.Route{}, "reader", tc.session)
		if err == nil || requestpolicy.Refusal(err).Status != tc.status || len(body) != 0 {
			t.Fatal(tc.status, string(body), err)
		}
	}
	r := httptest.NewRequest("GET", "https://gateway.invalid/", nil)
	r.Header.Add("Origin", "https://gateway.invalid")
	r.Header.Add("Origin", "https://other.invalid")
	if _, err := h.admitResearchRequest(httptest.NewRecorder(), r); requestpolicy.Refusal(err).Code != "code_research_origin_denied" {
		t.Fatal(err)
	}
}
