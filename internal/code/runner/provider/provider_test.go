package provider_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/host"
	"github.com/tyk-swe/olp/internal/code/runner/provider"
)

type step struct{ method, params, reply string }
type script struct {
	t     *testing.T
	steps []step
	fetch func(host.FetchRequest) *http.Response
}

func (s *script) Call(_ context.Context, method string, params, result any) error {
	s.t.Helper()
	if len(s.steps) == 0 || s.steps[0].method != method {
		s.t.Fatalf("unexpected call %s", method)
	}
	next := s.steps[0]
	s.steps = s.steps[1:]
	data, err := json.Marshal(params)
	if err != nil {
		s.t.Fatal(err)
	}
	var got, want any
	if json.Unmarshal(data, &got) != nil || json.Unmarshal([]byte(next.params), &want) != nil || !reflect.DeepEqual(got, want) {
		s.t.Fatalf("%s got %s, want %s", method, data, next.params)
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal([]byte(next.reply), result)
}

func (s *script) Fetch(_ context.Context, in host.FetchRequest) (*http.Response, error) {
	s.t.Helper()
	if s.fetch == nil {
		s.t.Fatal("unexpected fetch")
	}
	return s.fetch(in), nil
}

const refresh = `{"only":[],"ask":["p"],"refresh":["p"]}`
const account = `{"provider":"p","account":"p"}`
const listing = `[{"id":"p","name":"Plugin","signedIn":true,"accountId":"private","accounts":[{"key":"p","hint":"private"}],
 "usage":true,"checkin":true,"actions":true,"methods":[{"type":"api","keyAsked":true}],"options":[{"key":"fast","default":true}],
 "api":"https://provider.invalid/v2","npm":"@ai-sdk/openai-compatible","models":[
 {"id":"chat","apiId":"real","cost":{"input":2},"context":5000,"output":100,"headers":{"X-Key":"private"}},
 {"id":"msg","apiId":"real","npm":"@ai-sdk/anthropic","url":"https://model.invalid/v1"},
 {"id":"resp","npm":"@ai-sdk/openai","url":"https://model.invalid/v3"},
 {"id":"unknown","npm":"unknown","protocol":"chat"}]}]`

func TestDiscovery(t *testing.T) {
	rpc := &script{t: t, steps: []step{
		{"init", `{"plugins":[{"spec":"demo","target":"/plugin","options":{"fast":true}}],"piPath":"/runtime/pi.js","directory":"/state","authPath":"/state/auth.json","modelsDevPath":"/runtime/models.json"}`, `{"plugins":[{"spec":"demo","provides":["a","p"]}]}`},
		{"setProviderOptions", `{"options":{"a":{"fast":true},"p":{"fast":true}}}`, "null"},
		{"providers", "{}", `[{"id":"a"},{"id":"p"}]`},
		{"providers", refresh, listing},
	}}
	rows, err := provider.Init(t.Context(), rpc, "demo", json.RawMessage(`{"fast":true}`))
	if err != nil || len(rows) != 2 {
		t.Fatalf("init %v, %v", rows, err)
	}
	p, err := provider.List(t.Context(), rpc, "p")
	if err != nil || !p.SignedIn || !p.Actions || !p.Checkin || !p.Usage || !p.Methods[0].KeyAsked || !p.Options[0].Default {
		t.Fatalf("listing %+v, %v", p, err)
	}
	if len(p.Models) != 3 || p.Models[0].Protocol != code.ProtocolChat || p.Models[1].Protocol != code.ProtocolMessages || p.Models[2].Protocol != code.ProtocolResponses || p.Models[0].Cost.Input != 2 {
		t.Fatalf("models %+v", p.Models)
	}
	data, err := json.Marshal(p)
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatalf("public metadata %s, %v", data, err)
	}
}

func TestSignIn(t *testing.T) {
	rpc := &script{t: t, steps: []step{
		{"prompt", `{"provider":"p","method":1,"inputs":null}`, `{"prompt":{"type":"select","key":"region","options":[{"value":"us"}]}}`},
		{"validate", `{"provider":"p","method":1,"key":"region","value":"us"}`, `{"error":null}`},
		{"authorize", `{"provider":"p","account":"p","method":1,"inputs":{"region":"us"}}`, `{"ok":true,"session":"4","method":"code"}`},
		{"callback", `{"session":"4","code":"code"}`, `{"ok":true,"provider":"p","account":"p"}`},
		{"apiKey", `{"provider":"p","account":"p","method":0,"inputs":null,"key":"private"}`, `{"ok":true,"provider":"p","account":"p#2"}`},
	}}
	ctx := t.Context()
	prompt, err := provider.NextPrompt(ctx, rpc, "p", 1, nil)
	if err != nil || prompt == nil {
		t.Fatal(prompt, err)
	}
	value := prompt.Options[0].Value
	if msg, err := provider.Validate(ctx, rpc, "p", 1, prompt.Key, value); err != nil || msg != "" {
		t.Fatal(msg, err)
	}
	auth, err := provider.Authorize(ctx, rpc, "p", 1, map[string]string{prompt.Key: value})
	if err != nil || auth.Method != "code" {
		t.Fatal(auth, err)
	}
	if err := provider.Callback(ctx, rpc, "p", auth.Session, "code"); err != nil {
		t.Fatal(err)
	}
	if err := provider.APIKey(ctx, rpc, "p", 0, nil, "private"); err == nil {
		t.Fatal("accepted a second account")
	}
}

func TestAccount(t *testing.T) {
	rpc := &script{t: t, steps: []step{
		{"usage", `{"provider":"p","account":"p","asked":true}`, `{"windows":[{"used":0},{}],"actions":[{"id":"claim"}]}`},
		{"action", `{"provider":"p","account":"p","id":"claim"}`, `{"message":"claimed"}`},
		{"checkin", account, `{"outcome":"done","streak":5}`},
		{"keepSignedIn", account, `{"due":true,"gone":true,"error":"private"}`},
	}}
	ctx := t.Context()
	u, err := provider.Usage(ctx, rpc, "p")
	if err != nil || u.Windows[0].Used == nil || u.Windows[1].Used != nil {
		t.Fatal(u, err)
	}
	a, err := provider.Action(ctx, rpc, "p", u.Actions[0].ID)
	if err != nil || a.Message != "claimed" {
		t.Fatal(a, err)
	}
	c, err := provider.Checkin(ctx, rpc, "p")
	if err != nil || c.Streak != 5 {
		t.Fatal(c, err)
	}
	r, err := provider.KeepSignedIn(ctx, rpc, "p")
	if err == nil || !r.Gone || strings.Contains(err.Error(), "private") {
		t.Fatal(r, err)
	}
}

func TestFetch(t *testing.T) {
	for _, tc := range []struct {
		index                     int
		loader, url, media, reply string
	}{
		{0, `{"apiKey":"private"}`, "https://provider.invalid/v2/chat/completions", "application/json", `{"model":"real","content":"untouched"}`},
		{1, `{"fetch":true,"baseURL":"https://loader.invalid/","headers":{"Authorization":"private"}}`, "https://loader.invalid/v1/messages", "text/event-stream", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"real\"}}\n\ndata: [DONE]\n\n"},
		{2, `{"fetch":true}`, "https://model.invalid/v3/responses", "application/json", `{"model":"resp"}`},
	} {
		t.Run(tc.url, func(t *testing.T) {
			rpc := &script{t: t, steps: []step{{"providers", refresh, listing}, {"load", account, tc.loader}}}
			p, err := provider.List(t.Context(), rpc, "p")
			if err != nil {
				t.Fatal(err)
			}
			m := p.Models[tc.index]
			rpc.fetch = func(in host.FetchRequest) *http.Response {
				if in.URL != tc.url || in.Model != m.ID || in.Account != "p" || in.Provider != "p" || in.NPM != m.NPM || in.Session != "thread" || string(in.Body) != `{"model":"`+m.APIID+`","input":"`+m.ID+`"}` {
					t.Fatalf("request %+v", in)
				}
				data, err := json.Marshal(in.Headers)
				if err != nil || strings.Contains(string(data), "private") || in.Headers["accept"] != tc.media {
					t.Fatalf("headers %s", data)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {tc.media}, "Set-Cookie": {"private"}}, Body: io.NopCloser(strings.NewReader(tc.reply))}
			}
			headers := http.Header{"Authorization": {"private"}, "X-Api-Key": {"private"}, "Cookie": {"private"}, "X-Other": {"private"}, "Accept": {tc.media}}
			res, err := provider.Fetch(t.Context(), rpc, p, m, "thread", headers, []byte(`{"model":"`+m.ID+`","input":"`+m.ID+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			closeResponse(t, res)
			if err != nil || string(body) != strings.Replace(tc.reply, "real", m.ID, 1) || res.Header.Get("Set-Cookie") != "" {
				t.Fatalf("reply %s, %v", body, err)
			}
		})
	}
}

func closeResponse(t *testing.T, res *http.Response) {
	t.Helper()
	if res != nil && res.Body != nil {
		if err := res.Body.Close(); err != nil {
			t.Error(err)
		}
	}
}

func TestFetchRefusesUnboundRequests(t *testing.T) {
	rpc := &script{t: t, steps: []step{{"providers", refresh, listing}, {"load", account, `{}`}, {"load", account, `{"apiKey":"private","baseURL":"https://host.invalid/api?key=private"}`}}}
	p, err := provider.List(t.Context(), rpc, "p")
	if err != nil {
		t.Fatal(err)
	}
	m := p.Models[0]
	changed := m
	changed.URL = "https://elsewhere.invalid"
	for _, tc := range []struct {
		model provider.Model
		body  string
	}{
		{changed, `{"model":"chat"}`}, {m, `{"model":"other"}`}, {m, `{}`}, {m, `{"model":"chat"}`}, {m, `{"model":"chat"}`},
	} {
		res, err := provider.Fetch(t.Context(), rpc, p, tc.model, "thread", nil, []byte(tc.body))
		closeResponse(t, res)
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal(err)
		}
	}
	if len(rpc.steps) != 0 {
		t.Fatal("did not exercise loader failures")
	}
}

func TestFetchRefusesHTML(t *testing.T) {
	rpc := &script{t: t, steps: []step{{"providers", refresh, listing}, {"load", account, `{"headers":{"Authorization":"private"}}`}}, fetch: func(host.FetchRequest) *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader("<html>sign in</html>"))}
	}}
	p, err := provider.List(t.Context(), rpc, "p")
	if err != nil {
		t.Fatal(err)
	}
	res, err := provider.Fetch(t.Context(), rpc, p, p.Models[2], "thread", nil, []byte(`{"model":"resp"}`))
	closeResponse(t, res)
	if err == nil {
		t.Fatal("accepted a sign-in page as an API response")
	}
}

func TestSignInWithoutTextModels(t *testing.T) {
	const metadata = `[{"id":"p","api":"plugin://local/v1","methods":[{"type":"api"}],"npm":"@ai-sdk/openai-compatible","models":[
		{"id":"image","outputsSaid":true,"outputs":["image","video"],"also":["@ai-sdk/openai"]},
		{"id":"embedding","outputsSaid":true,"outputs":[]},
		{"id":"decision","decides":true,"outputsSaid":true,"outputs":["text"]}
	]}]`
	rpc := &script{t: t, steps: []step{
		{"providers", refresh, metadata},
		{"apiKey", `{"provider":"p","account":"p","method":0,"inputs":null,"key":"private"}`, `{"ok":true,"provider":"p","account":"p"}`},
		{"providers", refresh, strings.Replace(metadata, `"id":"p"`, `"id":"p","signedIn":true`, 1)},
	}}
	p, err := provider.List(t.Context(), rpc, "p")
	if err != nil || len(p.Methods) != 1 || p.Methods[0].Type != "api" || len(p.Models) != 0 {
		t.Fatal(p, err)
	}
	if err := provider.APIKey(t.Context(), rpc, p.ID, 0, nil, "private"); err != nil {
		t.Fatal(err)
	}
	signed, err := provider.List(t.Context(), rpc, p.ID)
	if err != nil || !signed.SignedIn || len(signed.Models) != 0 {
		t.Fatal(signed, err)
	}
}

func TestDeclaredRoutes(t *testing.T) {
	const metadata = `[{"id":"p","signedIn":true,"api":"https://host.invalid/${ACCOUNT}/v1","npm":"@ai-sdk/openai-compatible","models":[
		{"id":"alias","apiId":"real","url":"https://model.invalid/${ACCOUNT}/v1","outputsSaid":true,"outputs":["image","text"],
		 "also":["@ai-sdk/google","@ai-sdk/azure","@ai-sdk/openai","@ai-sdk/google-vertex/anthropic","@ai-sdk/anthropic","unknown"]},
		{"id":"alias","apiId":"duplicate"},{"id":"google","npm":"@ai-sdk/google"},
		{"id":"extra","npm":"unknown","also":["@ai-sdk/mistral"]}
	]}]`
	const resolved = `{"baseURL":"https://resolved.invalid/v1","fetch":true}`
	rpc := &script{t: t, steps: []step{{"providers", refresh, metadata}, {"load", account, resolved}, {"load", account, resolved}, {"load", account, resolved}}}
	p, err := provider.List(t.Context(), rpc, "p")
	if err != nil || len(p.Models) != 6 || p.Models[1].Protocol != code.ProtocolGemini || p.Models[4].Protocol != code.ProtocolGemini || p.Models[5].ID != "extra" || p.Models[5].Protocol != code.ProtocolChat {
		t.Fatal(p, err)
	}
	for _, tc := range []struct {
		index       int
		protocol    code.Protocol
		npm, suffix string
	}{
		{0, code.ProtocolChat, "@ai-sdk/openai-compatible", "/chat/completions"},
		{2, code.ProtocolResponses, "@ai-sdk/azure", "/responses"},
		{3, code.ProtocolMessages, "@ai-sdk/google-vertex/anthropic", "/messages"},
	} {
		m := p.Models[tc.index]
		if m.Protocol != tc.protocol || m.ID != "alias" {
			t.Fatal(m)
		}
		rpc.fetch = func(in host.FetchRequest) *http.Response {
			if in.NPM != tc.npm || in.URL != "https://resolved.invalid/v1"+tc.suffix || string(in.Body) != `{"model":"real","temperature":0}` {
				t.Fatalf("request %+v", in)
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"real"}`))}
		}
		res, err := provider.Fetch(t.Context(), rpc, p, m, "", nil, []byte(`{"model":"alias","temperature":0}`))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		closeResponse(t, res)
		if err != nil || string(body) != `{"model":"alias"}` {
			t.Fatal(string(body), err)
		}
	}
}

func TestUnresolvedRoutesNeverFetch(t *testing.T) {
	const metadata = `[{"id":"p","signedIn":true,"api":"https://host.invalid/${ACCOUNT}/v1","npm":"@ai-sdk/openai","models":[
		{"id":"a"},{"id":"b","url":"plugin://local/v1"},{"id":"c","url":"https://host.invalid/v1"}
	]}]`
	for _, tc := range []struct {
		index int
		base  string
	}{
		{0, ""},
		{1, ""},
		{2, "https://host.invalid/%7Baccount%7D/v1"},
		{2, "https://user:private@host.invalid"},
		{2, "ftp://host.invalid"},
		{2, "https://host.invalid/../v1"},
		{2, "https://host.invalid/v1?token=private"},
	} {
		rpc := &script{t: t, steps: []step{{"providers", refresh, metadata}, {"load", account, `{"fetch":true,"baseURL":"` + tc.base + `"}`}}}
		p, err := provider.List(t.Context(), rpc, "p")
		if err != nil || len(p.Models) != 3 {
			t.Fatal(p, err)
		}
		m := p.Models[tc.index]
		res, err := provider.Fetch(t.Context(), rpc, p, m, "", nil, []byte(`{"model":"`+m.ID+`"}`))
		closeResponse(t, res)
		if err == nil || len(rpc.steps) != 0 {
			t.Fatal(m, err)
		}
	}
}

func TestCopilotUsesAPIModelID(t *testing.T) {
	const metadata = `[{"id":"p","npm":"@ai-sdk/github-copilot","models":[
		{"id":"alias","apiId":"gpt-5"},{"id":"gpt-5","apiId":"gpt-5-mini"},{"id":"other"}
	]}]`
	rpc := &script{t: t, steps: []step{{"providers", refresh, metadata}}}
	p, err := provider.List(t.Context(), rpc, "p")
	if err != nil || len(p.Models) != 3 || p.Models[0].Protocol != code.ProtocolResponses || p.Models[1].Protocol != code.ProtocolChat || p.Models[2].Protocol != code.ProtocolChat {
		t.Fatal(p, err)
	}
}

func TestGeminiFetch(t *testing.T) {
	const metadata = `[{"id":"p","signedIn":true,"api":"https://provider.invalid","npm":"@ai-sdk/google","models":[
 {"id":"alias","apiId":"real-1.2","url":"https://model.invalid/v1"},
 {"id":"escape","apiId":"../other"},{"id":"encoded","apiId":"%2fother"},{"id":"query","apiId":"other?key=private"}
 ]}]`
	const payload = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
	const reply = `{"model":"real-1.2","modelVersion":"real-1.2","candidates":[]}`
	for _, tc := range []struct{ accept, loader, url, raw string }{
		{"application/json", `{"apiKey":"private"}`, "https://model.invalid/v1/models/real-1.2:generateContent", reply},
		{"text/event-stream", `{"apiKey":"private","baseURL":"https://loader.invalid/base/"}`, "https://loader.invalid/base/models/real-1.2:streamGenerateContent?alt=sse", "data: " + reply + "\n\n"},
	} {
		t.Run(tc.accept, func(t *testing.T) {
			t.Parallel()
			rpc := &script{t: t, steps: []step{{"providers", refresh, metadata}, {"load", account, tc.loader}}, fetch: func(in host.FetchRequest) *http.Response {
				if in.Model != "alias" || in.NPM != "@ai-sdk/google" || in.URL != tc.url || string(in.Body) != payload || in.Headers["accept"] != tc.accept || len(in.Headers) != 2 {
					t.Fatalf("unexpected Gemini request %+v", in)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {tc.accept}}, Body: io.NopCloser(strings.NewReader(tc.raw))}
			}}
			p, err := provider.List(t.Context(), rpc, "p")
			if err != nil || len(p.Models) != 1 || p.Models[0].Protocol != code.ProtocolGemini {
				t.Fatal(p, err)
			}
			model := p.Models[0]
			changed := model
			changed.APIID = "other"
			rejected, err := provider.Fetch(t.Context(), rpc, p, changed, "", nil, []byte(payload))
			closeResponse(t, rejected)
			if err == nil {
				t.Fatal("accepted changed API ID")
			}
			headers := http.Header{"Accept": {tc.accept}, "X-Goog-Api-Key": {"private"}}
			res, err := provider.Fetch(t.Context(), rpc, p, model, "", headers, []byte(payload))
			if err != nil {
				t.Fatal(err)
			}
			defer closeResponse(t, res)
			raw, err := io.ReadAll(res.Body)
			if err != nil || string(raw) != tc.raw {
				t.Fatal(string(raw), err)
			}
		})
	}
}
