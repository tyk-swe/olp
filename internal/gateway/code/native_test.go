package code

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/claude"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestNativeRequestSelection(t *testing.T) {
	const messages = `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}],"max_tokens":10,"extra":true}`
	const responses = `{"model":"m","input":[{"role":"user","content":"hi"}]}`
	const frame = `{"type":"response.create","model":"m","input":[]}`
	codex := http.Header{"User-Agent": {"codex_exec/0.177.3"}, "Originator": {"codex_exec"}, "Thread-Id": {"thread"}}
	cc := http.Header{"User-Agent": {"claude-cli/2.1.346 (external, cli)"}, "X-Claude-Code-Session-Id": {"session"}, "Anthropic-Version": {"2023-06-01"}}
	oc := http.Header{"User-Agent": {"opencode/1.19.6"}, "X-Opencode-Session-Id": {"ses_abc"}}
	pi := http.Header{"User-Agent": {"pi/1.10.0 (linux; node/v24; x64)"}, "X-Stainless-Lang": {"js"}, "X-Stainless-Runtime": {"node"}}
	for _, tc := range []struct {
		name   string
		vendor code.Adapter
		path   string
		h      http.Header
		body   string
		ws     bool
		want   cloak.Profile
	}{
		{"Claude", code.AdapterClaude, "v1/messages", cc, messages, false, cloak.ProfileNone},
		{"Claude on Go", code.AdapterOpenCodeGo, "v1/messages", cc, messages, false, cloak.ProfileNone},
		{"native Codex", code.AdapterCodex, "responses", codex, responses, false, cloak.ProfileNone},
		{"compact", code.AdapterCodex, "responses/compact", codex, responses, false, cloak.ProfileNone},
		{"WS", code.AdapterCodex, "responses", codex, frame, true, cloak.ProfileNone},
		{"WS incomplete", code.AdapterCodex, "responses", codex, `{"type":"response.create","model":"m"}`, true, cloak.ProfileCodexCLI},
		{"native GLM Responses", code.AdapterZAICoding, "responses", codex, responses, false, cloak.ProfileNone},

		{"OpenCode Responses", code.AdapterOpenDesignGo, "v1/responses", oc, responses, false, cloak.ProfileNone},
		{"OpenCode chat", code.AdapterKimiCode, "v1/chat/completions", oc, messages, false, cloak.ProfileNone},
		{"Pi chat", code.AdapterZAICoding, "v1/chat/completions", pi, messages, false, cloak.ProfileNone},
		{"Qwen", code.AdapterMiniMaxPlan, "v1/chat/completions", http.Header{"User-Agent": {"QwenCode/0.30.6 (linux; x64)"}, "X-Stainless-Lang": {"js"}, "X-Stainless-Runtime": {"node"}}, messages, false, cloak.ProfileNone},
		{"Kimi", code.AdapterKimiCode, "v1/chat/completions", http.Header{"User-Agent": {"kimi-code-cli/2.10.1"}, "X-Msh-Platform": {"kimi_code_cli"}, "X-Msh-Version": {"2.10.1"}}, messages, false, cloak.ProfileNone},
		{"Kimi custom gateway", code.AdapterKimiCode, "v1/chat/completions", http.Header{"User-Agent": {"kimi-code-cli/2.10.1"}, "X-Stainless-Lang": {"js"}, "X-Stainless-Runtime": {"node"}}, messages, false, cloak.ProfileNone},
		{"Pi without SDK", code.AdapterZAICoding, "v1/chat/completions", http.Header{"User-Agent": {"pi/1.10.0 (linux; node/v24; x64)"}}, messages, false, cloak.ProfileZhipuGLM},
		{"wrong client", code.AdapterOpenDesignGo, "v1/chat/completions", pi, messages, false, cloak.ProfileOpenDesignGo},
		{"generic", code.AdapterOpenCodeGo, "v1/chat/completions", http.Header{}, messages, false, cloak.ProfileOpenCodeCLI},
		{"incomplete", code.AdapterCodex, "responses", http.Header{"User-Agent": {"codex_cli_rs/1.0"}}, responses, false, cloak.ProfileCodexCLI},
		{"session alone", code.AdapterClaude, "v1/messages", http.Header{"X-Claude-Code-Session-Id": {"s"}}, messages, false, cloak.ProfileClaudeCodeCLI},
		{"duplicate", code.AdapterCodex, "responses", http.Header{"User-Agent": {"codex_cli_rs/1.0", "other"}, "Originator": {"codex_cli_rs"}}, responses, false, cloak.ProfileCodexCLI},
		{"invalid message shape", code.AdapterClaude, "v1/messages", cc, `{"model":"m","messages":[{"role":"user","content":false}],"max_tokens":1}`, false, cloak.ProfileClaudeCodeCLI},
		{"invalid input shape", code.AdapterCodex, "responses", codex, `{"model":"m","input":[1]}`, false, cloak.ProfileCodexCLI},
		{"wrong body", code.AdapterClaude, "v1/messages", cc, responses, false, cloak.ProfileClaudeCodeCLI},
		{"wrong envelope", code.AdapterCodex, "responses", codex, messages, false, cloak.ProfileCodexCLI},
		{"translation", code.AdapterCodex, "v1/messages", cc, messages, false, cloak.ProfileCodexCLI},
		{"required envelope", code.AdapterAntigravity, "v1/chat/completions", oc, strings.Replace(messages, `"m"`, `"gemini-model"`, 1), false, cloak.ProfileAntigravity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.h.Clone()
			if !tc.ws {
				h.Set("Content-Type", "application/json; charset=utf-8")
			}
			in, _ := codeIngressFor(tc.path)
			obs, err := classifyCode(in, []byte(tc.body), h, tc.ws)
			if err != nil {
				t.Fatal(err)
			}
			vendor, _ := adapter.Lookup(tc.vendor)
			route := code.Route{Translation: true}
			e, ok := adapter.RouteEndpoint(route, vendor, tc.path, obs.Operation.Model)
			if !ok {
				t.Fatal("missing endpoint")
			}
			if got := resolveCloakProfile(codeTarget{adapter: vendor, endpoint: e}, route, in, obs.Operation.Model, obs.NativeClient); got != tc.want {
				t.Fatalf("client %q selected %q, want %q", obs.NativeClient, got, tc.want)
			}
		})
	}
}

func TestNativeCodexBodyOnlyLineage(t *testing.T) {
	h := http.Header{"User-Agent": {"codex_exec/0.177.3"}, "Originator": {"codex_exec"}, "Content-Type": {"application/json"}}
	b := []byte(`{"model":"example","input":[],"client_metadata":{"thread_id":"thread-1"}}`)
	for _, path := range []string{"responses", "v1/responses"} {
		in, _ := codeIngressFor(path)
		obs, err := classifyCode(in, b, h, false)
		if err != nil || obs.Operation.Identity.Conversation != "thread-1" {
			t.Errorf("%s: got %v %v", path, obs.Operation.Identity, err)
		}
	}
}

func TestNativeMessagesForwarding(t *testing.T) {
	const body = `{ "model" : "public", "max_tokens":42, "messages":[{"role":"user","content":"hi"}],
 "system":"client instructions", "stream":true, "tools":[{"name":"custom_tool","input_schema":{"type":"object"}}], "unknown":1.00 }`
	for _, model := range []string{"public", "real"} {
		t.Run(model, func(t *testing.T) {
			raw := gzipBytes(t, []byte(body))
			r := httptest.NewRequest(http.MethodPost, "http://olp/code/team/v1/messages?test=a%20b&test=c", bytes.NewReader(raw))
			r.Header = http.Header{"Content-Encoding": {"gzip"}, "Content-Type": {"application/json"}, "User-Agent": {"claude-cli/2.1.346"}, "X-Claude-Code-Session-Id": {"session"}, "Anthropic-Version": {"2023-06-01"}, "Anthropic-Beta": {"new-beta," + claude.OAuthBeta}, "Authorization": {"Bearer olp_key"}, "Cookie": {"cookie"}, "X-Api-Key": {"key"}, "X-Olp-Code-Model": {"public"}, "X-Forwarded-For": {"private"}, "X-Future": {"keep"}}
			r.Trailer = http.Header{"X-Checksum": {"abc"}, "Authorization": {"secret"}}
			f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now())
			vendor, _ := adapter.Lookup(code.AdapterClaude)
			in, _ := codeIngressFor("v1/messages")
			endpoint, _ := vendor.Endpoint(in.path)
			obs, err := classifyCode(in, []byte(body), r.Header, false)
			if err != nil {
				t.Fatal(err)
			}
			a := &codeAttempt{attemptSpec: attemptSpec{
				adapter: vendor.Adapter, endpoint: endpoint, forwarder: f, model: model, publicModel: "public",
				cloakProfile: resolveCloakProfile(codeTarget{adapter: vendor, endpoint: endpoint}, code.Route{}, in, model, obs.NativeClient),
				permit:       sessions.Permit{Account: code.Account{ID: "account"}},
				config:       routing.Configuration{Identity: config.Identity[string]{Endpoint: "http://127.0.0.1"}},
				auth:         code.Authorization{Headers: http.Header{"Authorization": {"Bearer provider"}, "Anthropic-Beta": {claude.OAuthBeta}}},
			}}
			payload, err := buildCodePayload(a, r, in, raw, []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			out, err := a.cloakRequest(r, payload, false, false)
			if err != nil {
				t.Fatal(err)
			}
			request, err := buildCodeHTTPRequest(t.Context(), r, a, payload, out, model != "public", true)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = request.Body.Close() }()
			got, err := io.ReadAll(request.Body)
			want, encoding := raw, "gzip"
			if model != "public" {
				want, encoding = []byte(strings.Replace(body, "public", model, 1)), ""
			}
			if err != nil || !bytes.Equal(got, want) || request.Header.Get("Content-Encoding") != encoding || request.URL.RawQuery != r.URL.RawQuery || out.Uncloaker != nil || out.HeaderOrder != nil {
				t.Fatalf("unexpected edits: %v, %q", err, got)
			}
			for _, key := range []string{"User-Agent", "X-Claude-Code-Session-Id", "Anthropic-Beta", "Anthropic-Version", "X-Future"} {
				if strings.Join(request.Header.Values(key), ",") != r.Header.Get(key) {
					t.Errorf("%s changed", key)
				}
			}
			if request.Header.Get("Authorization") != "Bearer provider" || request.Trailer.Get("X-Checksum") != "abc" || request.Trailer.Get("Authorization") != "" {
				t.Fatal("invalid credentials or trailers")
			}
			for _, key := range []string{"Cookie", "X-Api-Key", "X-Olp-Code-Model", "X-Forwarded-For"} {
				if request.Header.Get(key) != "" {
					t.Errorf("%s leaked", key)
				}
			}
		})
	}
}

func TestNativePlanEndpoints(t *testing.T) {
	for _, tc := range []struct{ profile, path string }{
		{plans.KimiProfile, "/coding/v1/responses"}, {plans.KimiCNProfile, "/coding/v1/responses"},
		{plans.QwenTokenPlanProfile, "/compatible-mode/v1/responses"}, {plans.QwenTokenPlanCNProfile, "/compatible-mode/v1/responses"},
		{plans.ZAIProfile, "/api/v1/responses"}, {plans.BigModelProfile, "/api/v1/responses"},
		{plans.MiniMaxProfile, "/v1/responses"}, {plans.MiniMaxCNProfile, "/v1/responses"},
		{plans.OpenCodeGoProfile, "/inference/go/openai/v1/responses"},
	} {
		for _, path := range []string{"responses", "v1/responses"} {
			t.Run(tc.profile+"/"+path, func(t *testing.T) {
				vendor, ok := adapter.ForConnection("plugin", "grant", tc.profile)
				e, served := vendor.Endpoint(path)
				if !ok || !served || !e.Supports(adapter.HTTP) || e.Supports(adapter.WebSocket) || e.CredentialHeader != "Authorization" {
					t.Fatal("bad endpoint")
				}
				f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now())
				base, _ := vendor.Address(tc.profile)
				a := &codeAttempt{attemptSpec: attemptSpec{forwarder: f, adapter: vendor.Adapter, endpoint: e, config: routing.Configuration{Identity: config.Identity[string]{Endpoint: base}}}}
				r := httptest.NewRequest(http.MethodPost, "http://localhost/", nil)
				req, err := buildCodeHTTPRequest(t.Context(), r, a, codePayload{}, cloak.CloakedRequest{Headers: http.Header{}}, false, true)
				if err != nil {
					t.Fatal(err)
				}
				if req.URL.Path != tc.path || !strings.HasPrefix(req.URL.String(), "https://"+endpointHost(base)+"/") {
					t.Fatalf("upstream %s", req.URL)
				}
			})
		}
	}
}

func TestWebSocketNativeIsolationPreservesFrame(t *testing.T) {
	const prefix = `{ "type":"response.create", "model":"m", "input":[], "extra":1.200`
	loop := codeWSLoop{
		r:         httptest.NewRequest(http.MethodGet, "http://localhost/", nil),
		handshake: codeWebSocketHandshake{connection: &codeAttempt{attemptSpec: attemptSpec{cloakProfile: cloak.ProfileNone}}},
		active:    &codeAttempt{attemptSpec: attemptSpec{cloakProfile: cloak.ProfileNone, conversationID: "original"}},
	}
	for _, key := range []string{"", `,"prompt_cache_key":"original"`} {
		body := []byte(prefix + key + " }")
		loop.handshake.connection.isolatedSession = "original"
		got, err := loop.codexMessage(body)
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("native frame changed: %s, %v", got, err)
		}
		loop.handshake.connection.isolatedSession = "isolated"
		got, err = loop.codexMessage(body)
		if err != nil || !strings.Contains(string(got), `"prompt_cache_key":"isolated"`) || !bytes.HasPrefix(got, []byte(prefix)) || bytes.Contains(got, []byte("original")) {
			t.Fatalf("unexpected isolation change: %s, %v", got, err)
		}
	}
}

func TestNativeHeaderRequirements(t *testing.T) {
	a := codeAttempt{attemptSpec: attemptSpec{adapter: code.AdapterClaude, auth: code.Authorization{Headers: http.Header{"Anthropic-Beta": {claude.OAuthBeta}}}}}
	for _, beta := range []string{"feature-v1", "feature-v1, " + claude.OAuthBeta} {
		h := a.headers(http.Header{"Anthropic-Beta": {beta}})
		if got := strings.Join(h.Values("Anthropic-Beta"), ","); strings.Count(got, claude.OAuthBeta) != 1 || !strings.HasPrefix(got, beta) {
			t.Fatal(got)
		}
	}
	a = codeAttempt{attemptSpec: attemptSpec{adapter: code.AdapterOpenCodeGo, nativeClient: adapter.ClientPi}}
	h := http.Header{"X-Session-Affinity": {"client-session"}}
	if a.headers(h).Get("X-Opencode-Session") != "client-session" {
		t.Fatal("lost Go session")
	}
	h.Set("X-Opencode-Session", "original")
	if a.headers(h).Get("X-Opencode-Session") != "original" {
		t.Fatal("overwrote Go session")
	}
}
