package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/code"
)

const refresh = `{"only":[],"ask":["p"],"refresh":["p"]}`
const accountParams = `{"provider":"p","account":"p"}`
const listing = `[{"id":"p","name":"Plugin","signedIn":true,"accountId":"private","accounts":[{"key":"p","hint":"private"}],
 "usage":true,"checkin":true,"actions":true,"methods":[{"type":"api","keyAsked":true}],"options":[{"key":"fast","default":true}],
 "api":"https://provider.invalid/v2","npm":"@ai-sdk/openai-compatible","models":[
 {"id":"chat","apiId":"real","cost":{"input":2},"context":5000,"output":100,"headers":{"X-Key":"private"}},
 {"id":"msg","apiId":"real","npm":"@ai-sdk/anthropic","url":"https://model.invalid/v1"},
 {"id":"resp","npm":"@ai-sdk/openai","url":"https://model.invalid/v3"},
 {"id":"unknown","npm":"unknown","protocol":"chat"}]}]`

func TestDiscovery(t *testing.T) {
	t.Parallel()
	rpc := &script{t: t, calls: []call{
		{"init", `{"plugins":[{"spec":"demo","target":"/plugin","options":{"fast":true}}],"piPath":"/runtime/pi.js","directory":"/state","authPath":"/state/auth.json","modelsDevPath":"/runtime/models.json"}`, `{"plugins":[{"spec":"demo","provides":["a","p"]}]}`},
		{"setProviderOptions", `{"options":{"a":{"fast":true},"p":{"fast":true}}}`, "null"},
		{"providers", "{}", `[{"id":"a"},{"id":"p"}]`},
		{"providers", refresh, listing},
	}}
	rows, err := initProviders(t.Context(), rpc, "demo", json.RawMessage(`{"fast":true}`))
	if err != nil || len(rows) != 2 {
		t.Fatalf("init %v, %v", rows, err)
	}
	p, err := listProvider(t.Context(), rpc, "p")
	if err != nil || !p.SignedIn || !p.Actions || !p.Checkin || !p.Usage || !p.Methods[0].KeyAsked || !p.Options[0].Default {
		t.Fatalf("listing %+v, %v", p, err)
	}
	if len(p.Models) != 3 || p.Models[0].Protocol != code.ProtocolChat || p.Models[1].Protocol != code.ProtocolMessages || p.Models[2].Protocol != code.ProtocolResponses {
		t.Fatalf("models %+v", p.Models)
	}
	data, err := json.Marshal(p)
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatalf("public metadata %s, %v", data, err)
	}
}

func TestProviderFetch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		index                     int
		loader, url, media, reply string
	}{
		{0, `{"apiKey":"private"}`, "https://provider.invalid/v2/chat/completions", "application/json", `{"model":"real","content":"untouched"}`},
		{1, `{"fetch":true,"baseURL":"https://loader.invalid/","headers":{"Authorization":"private"}}`, "https://loader.invalid/v1/messages", "text/event-stream", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"real\"}}\n\ndata: [DONE]\n\n"},
		{2, `{"fetch":true}`, "https://model.invalid/v3/responses", "application/json", `{"model":"resp"}`},
	} {
		t.Run(tc.url, func(t *testing.T) {
			rpc := &script{t: t, calls: []call{{"providers", refresh, listing}, {"load", accountParams, tc.loader}}}
			p, err := listProvider(t.Context(), rpc, "p")
			if err != nil {
				t.Fatal(err)
			}
			m := p.Models[tc.index]
			rpc.fetch = func(_ context.Context, in FetchRequest) (*http.Response, error) {
				if in.URL != tc.url || in.Model != m.ID || in.Account != "p" || in.Provider != "p" || in.NPM != m.NPM || in.Session != "thread" || string(in.Body) != `{"model":"`+m.APIID+`","input":"`+m.ID+`"}` {
					t.Fatalf("request %+v", in)
				}
				data, err := json.Marshal(in.Headers)
				if err != nil || strings.Contains(string(data), "private") || in.Headers["accept"] != tc.media {
					t.Fatalf("headers %s", data)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {tc.media}, "Set-Cookie": {"private"}}, Body: io.NopCloser(strings.NewReader(tc.reply))}, nil
			}
			headers := http.Header{"Authorization": {"private"}, "X-Api-Key": {"private"}, "Cookie": {"private"}, "X-Other": {"private"}, "Accept": {tc.media}}
			res, err := fetchProvider(t.Context(), rpc, p, m, "thread", headers, []byte(`{"model":"`+m.ID+`","input":"`+m.ID+`"}`))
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
	t.Parallel()
	rpc := &script{t: t, calls: []call{{"providers", refresh, listing}, {"load", accountParams, `{}`}, {"load", accountParams, `{"apiKey":"private","baseURL":"https://host.invalid/api?key=private"}`}}}
	p, err := listProvider(t.Context(), rpc, "p")
	if err != nil {
		t.Fatal(err)
	}
	m := p.Models[0]
	changed := m
	changed.URL = "https://elsewhere.invalid"
	for _, tc := range []struct {
		model Model
		body  string
	}{
		{changed, `{"model":"chat"}`}, {m, `{"model":"other"}`}, {m, `{}`}, {m, `{"model":"chat"}`}, {m, `{"model":"chat"}`},
	} {
		res, err := fetchProvider(t.Context(), rpc, p, tc.model, "thread", nil, []byte(tc.body))
		closeResponse(t, res)
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal(err)
		}
	}
	if len(rpc.calls) != 0 {
		t.Fatal("did not exercise loader failures")
	}
}

func TestFetchRefusesHTML(t *testing.T) {
	t.Parallel()
	rpc := &script{t: t, calls: []call{{"providers", refresh, listing}, {"load", accountParams, `{"headers":{"Authorization":"private"}}`}}, fetch: func(context.Context, FetchRequest) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader("<html>sign in</html>"))}, nil
	}}
	p, err := listProvider(t.Context(), rpc, "p")
	if err != nil {
		t.Fatal(err)
	}
	res, err := fetchProvider(t.Context(), rpc, p, p.Models[2], "thread", nil, []byte(`{"model":"resp"}`))
	closeResponse(t, res)
	if err == nil {
		t.Fatal("accepted a sign-in page as an API response")
	}
}

func TestSignInWithoutTextModels(t *testing.T) {
	t.Parallel()
	const metadata = `[{"id":"p","api":"plugin://local/v1","methods":[{"type":"api"}],"npm":"@ai-sdk/openai-compatible","models":[
		{"id":"image","outputsSaid":true,"outputs":["image","video"],"also":["@ai-sdk/openai"]},
		{"id":"embedding","outputsSaid":true,"outputs":[]},
		{"id":"decision","decides":true,"outputsSaid":true,"outputs":["text"]}
	]}]`
	rpc := &script{t: t, calls: []call{
		{"providers", refresh, metadata},
		{"apiKey", `{"provider":"p","account":"p","method":0,"inputs":null,"key":"private"}`, `{"ok":true,"provider":"p","account":"p"}`},
		{"providers", refresh, strings.Replace(metadata, `"id":"p"`, `"id":"p","signedIn":true`, 1)},
	}}
	p, err := listProvider(t.Context(), rpc, "p")
	if err != nil || len(p.Methods) != 1 || p.Methods[0].Type != "api" || len(p.Models) != 0 {
		t.Fatal(p, err)
	}
	a := Agent{rpc: rpc, current: p}
	if _, err := a.apiKey(t.Context(), login{}, "private"); err != nil || !a.current.SignedIn || len(a.current.Models) != 0 {
		t.Fatal(a.current, err)
	}
}

func TestDeclaredRoutes(t *testing.T) {
	t.Parallel()
	const metadata = `[{"id":"p","signedIn":true,"api":"https://host.invalid/${ACCOUNT}/v1","npm":"@ai-sdk/openai-compatible","models":[
		{"id":"alias","apiId":"real","url":"https://model.invalid/${ACCOUNT}/v1","outputsSaid":true,"outputs":["image","text"],
		 "also":["@ai-sdk/google","@ai-sdk/azure","@ai-sdk/openai","@ai-sdk/google-vertex/anthropic","@ai-sdk/anthropic","unknown"]},
		{"id":"alias","apiId":"duplicate"},{"id":"google","npm":"@ai-sdk/google"},
		{"id":"extra","npm":"unknown","also":["@ai-sdk/mistral"]}
	]}]`
	const resolved = `{"baseURL":"https://resolved.invalid/v1","fetch":true}`
	rpc := &script{t: t, calls: []call{{"providers", refresh, metadata}, {"load", accountParams, resolved}, {"load", accountParams, resolved}, {"load", accountParams, resolved}}}
	p, err := listProvider(t.Context(), rpc, "p")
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
		rpc.fetch = func(_ context.Context, in FetchRequest) (*http.Response, error) {
			if in.NPM != tc.npm || in.URL != "https://resolved.invalid/v1"+tc.suffix || string(in.Body) != `{"model":"real","temperature":0}` {
				t.Fatalf("request %+v", in)
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"real"}`))}, nil
		}
		res, err := fetchProvider(t.Context(), rpc, p, m, "", nil, []byte(`{"model":"alias","temperature":0}`))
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
	t.Parallel()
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
		rpc := &script{t: t, calls: []call{{"providers", refresh, metadata}, {"load", accountParams, `{"fetch":true,"baseURL":"` + tc.base + `"}`}}}
		p, err := listProvider(t.Context(), rpc, "p")
		if err != nil || len(p.Models) != 3 {
			t.Fatal(p, err)
		}
		m := p.Models[tc.index]
		res, err := fetchProvider(t.Context(), rpc, p, m, "", nil, []byte(`{"model":"`+m.ID+`"}`))
		closeResponse(t, res)
		if err == nil || len(rpc.calls) != 0 {
			t.Fatal(m, err)
		}
	}
}

func TestCopilotUsesAPIModelID(t *testing.T) {
	t.Parallel()
	const metadata = `[{"id":"p","npm":"@ai-sdk/github-copilot","models":[
		{"id":"alias","apiId":"gpt-5"},{"id":"gpt-5","apiId":"gpt-5-mini"},{"id":"other"}
	]}]`
	rpc := &script{t: t, calls: []call{{"providers", refresh, metadata}}}
	p, err := listProvider(t.Context(), rpc, "p")
	if err != nil || len(p.Models) != 3 || p.Models[0].Protocol != code.ProtocolResponses || p.Models[1].Protocol != code.ProtocolChat || p.Models[2].Protocol != code.ProtocolChat {
		t.Fatal(p, err)
	}
}

func TestGeminiFetch(t *testing.T) {
	t.Parallel()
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
			rpc := &script{t: t, calls: []call{{"providers", refresh, metadata}, {"load", accountParams, tc.loader}}, fetch: func(_ context.Context, in FetchRequest) (*http.Response, error) {
				if in.Model != "alias" || in.NPM != "@ai-sdk/google" || in.URL != tc.url || string(in.Body) != payload || in.Headers["accept"] != tc.accept || len(in.Headers) != 2 {
					t.Fatalf("unexpected Gemini request %+v", in)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {tc.accept}}, Body: io.NopCloser(strings.NewReader(tc.raw))}, nil
			}}
			p, err := listProvider(t.Context(), rpc, "p")
			if err != nil || len(p.Models) != 1 || p.Models[0].Protocol != code.ProtocolGemini {
				t.Fatal(p, err)
			}
			model := p.Models[0]
			changed := model
			changed.APIID = "other"
			rejected, err := fetchProvider(t.Context(), rpc, p, changed, "", nil, []byte(payload))
			closeResponse(t, rejected)
			if err == nil {
				t.Fatal("accepted changed API ID")
			}
			headers := http.Header{"Accept": {tc.accept}, "X-Goog-Api-Key": {"private"}}
			res, err := fetchProvider(t.Context(), rpc, p, model, "", headers, []byte(payload))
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
