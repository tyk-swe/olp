package code

import (
	"bytes"
	"encoding/json"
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
	"github.com/tyk-swe/olp/internal/platform/egress"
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
		{"Claude", code.AdapterClaude, "v1/messages", cc, messages, false, cloak.ProfileClaudeCodeCLI},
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
			r.Header = http.Header{"Content-Encoding": {"gzip"}, "Content-Type": {"application/json"}, "User-Agent": {"claude-cli/2.1.346"}, "X-Claude-Code-Session-Id": {"session"}, "Anthropic-Version": {"2023-06-01"}, "Anthropic-Beta": {"new-beta," + claude.OAuthBeta}, "Authorization": {"Bearer olp_key"}, "Cookie": {"cookie"}, "X-Api-Key": {"key"}, "X-Olp-Code-Model": {"public"}, "X-Forwarded-For": {"private"}, "X-Future": {"keep"}, "X-Cursor-Checksum": {"leak"}, "X-Cline-Task-Id": {"leak"}, "X-Litellm-Api-Key": {"leak"}}
			r.Trailer = http.Header{"X-Checksum": {"abc"}, "Authorization": {"secret"}}
			f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now())
			vendor, _ := adapter.Lookup(code.AdapterOpenCodeGo)
			in, _ := codeIngressFor("v1/messages")
			endpoint, _ := vendor.Endpoint(in.path)
			obs, err := classifyCode(in, []byte(body), r.Header, false)
			if err != nil {
				t.Fatal(err)
			}
			a := &codeAttempt{attemptSpec: attemptSpec{
				adapter: vendor.Adapter, endpoint: endpoint, forwarder: f, model: model, publicModel: "public",
				nativeClient: obs.NativeClient,
				cloakProfile: resolveCloakProfile(codeTarget{adapter: vendor, endpoint: endpoint}, code.Route{}, in, model, obs.NativeClient),
				permit:       sessions.Permit{Account: code.Account{ID: "account"}},
				config:       routing.Configuration{Identity: config.Identity[string]{Endpoint: "http://127.0.0.1"}},
				auth:         code.Authorization{Headers: http.Header{"Authorization": {"Bearer provider"}, "Anthropic-Beta": {claude.OAuthBeta}}},
			}}
			if a.cloakProfile != cloak.ProfileNone {
				t.Fatalf("expected ProfileNone for OpenCodeGo native Messages, got %q", a.cloakProfile)
			}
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
			for _, key := range []string{"User-Agent", "Anthropic-Beta", "Anthropic-Version", "X-Future"} {
				if strings.Join(request.Header.Values(key), ",") != r.Header.Get(key) {
					t.Errorf("%s changed: got %q, want %q", key, strings.Join(request.Header.Values(key), ","), r.Header.Get(key))
				}
			}
			if request.Header.Get("Authorization") != "Bearer provider" || request.Trailer.Get("X-Checksum") != "abc" || request.Trailer.Get("Authorization") != "" {
				t.Fatal("invalid credentials or trailers")
			}
			for _, key := range []string{"Cookie", "X-Api-Key", "X-Olp-Code-Model", "X-Forwarded-For", "X-Claude-Code-Session-Id", "X-Cursor-Checksum", "X-Cline-Task-Id", "X-Litellm-Api-Key"} {
				if request.Header.Get(key) != "" {
					t.Errorf("%s leaked", key)
				}
			}
		})
	}
}

func TestNativeClaudeCodeOAuthForwarding(t *testing.T) {
	const accountUUID = "11111111-2222-3333-4444-555555555555"
	const callerUUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	const sessionUUID = "99999999-8888-7777-6666-555555555555"
	const body = `{"model":"public","max_tokens":42,"metadata":{"user_id":"{\"device_id\":\"caller-device\",\"account_uuid\":\"` + callerUUID + `\",\"session_id\":\"` + sessionUUID + `\"}"},"messages":[{"role":"user","content":"hi"}],"system":"client instructions","stream":true,"tools":[{"name":"custom_tool","input_schema":{"type":"object"}}],"unknown":1.00}`

	for _, model := range []string{"public", "real"} {
		t.Run(model, func(t *testing.T) {
			raw := gzipBytes(t, []byte(body))
			r := httptest.NewRequest(http.MethodPost, "http://olp/code/team/v1/messages?test=a%20b", bytes.NewReader(raw))
			r.Header = http.Header{
				"Content-Encoding":         {"gzip"},
				"Content-Type":             {"application/json"},
				"User-Agent":               {"claude-cli/2.1.346 (external, cli)"},
				"X-Claude-Code-Session-Id": {sessionUUID},
				"Anthropic-Version":        {"2023-06-01"},
				"Anthropic-Beta":           {"new-beta,refused-beta," + claude.OAuthBeta},
				"Authorization":            {"Bearer olp_key"},
				"Cookie":                   {"cookie"},
				"X-Api-Key":                {"key"},
				"X-Olp-Code-Model":         {"public"},
				"X-Forwarded-For":          {"private"},
				"X-Cursor-Checksum":        {"cursor-leak"},
				"X-Cline-Task-Id":          {"cline-leak"},
				"X-Litellm-Api-Key":        {"litellm-leak"},
				"X-Openrouter-Title":       {"openrouter-leak"},
				"X-Future":                 {"keep"},
			}
			f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now())
			vendor, _ := adapter.Lookup(code.AdapterClaude)
			in, _ := codeIngressFor("v1/messages")
			endpoint, _ := vendor.Endpoint(in.path)
			obs, err := classifyCode(in, []byte(body), r.Header, false)
			if err != nil {
				t.Fatal(err)
			}
			if obs.NativeClient != adapter.ClientClaudeCode {
				t.Fatalf("obs.NativeClient = %q, want %q", obs.NativeClient, adapter.ClientClaudeCode)
			}
			profile := resolveCloakProfile(codeTarget{adapter: vendor, endpoint: endpoint}, code.Route{}, in, model, obs.NativeClient)
			if profile != cloak.ProfileClaudeCodeCLI {
				t.Fatalf("resolveCloakProfile = %q, want %q", profile, cloak.ProfileClaudeCodeCLI)
			}
			a := &codeAttempt{attemptSpec: attemptSpec{
				adapter:      vendor.Adapter,
				endpoint:     endpoint,
				forwarder:    f,
				model:        model,
				publicModel:  "public",
				nativeClient: obs.NativeClient,
				cloakProfile: profile,
				upstreamHost: "127.0.0.1",
				permit:       sessions.Permit{Account: code.Account{ID: "account-1", Principal: "claude:" + accountUUID}},
				config:       routing.Configuration{Identity: config.Identity[string]{Endpoint: "http://127.0.0.1"}},
				auth:         code.Authorization{Headers: http.Header{"Authorization": {"Bearer provider"}, "Anthropic-Beta": {claude.OAuthBeta}}},
			}}
			f.cloakEngine().SetBetaPassthroughAllowlist([]string{"new-beta", "refused-beta"})
			f.cloakEngine().RecordBetaRefusal(a.upstreamKey(), http.StatusBadRequest, []byte("unsupported beta header(s): refused-beta"))

			payload, err := buildCodePayload(a, r, in, raw, []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			out, err := a.cloakRequest(r, payload, false, false)
			if err != nil {
				t.Fatal(err)
			}
			if out.Uncloaker != nil {
				t.Fatal("native Claude Code request must not alias tools / attach uncloaker")
			}
			if out.HeaderOrder == nil {
				t.Fatal("native Claude Code request must set HeaderOrder")
			}

			request, err := buildCodeHTTPRequest(t.Context(), r, a, payload, out, model != "public", true)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = request.Body.Close() }()
			gotBody, err := io.ReadAll(request.Body)
			if err != nil {
				t.Fatal(err)
			}

			var parsed struct {
				Model    string `json:"model"`
				Metadata struct {
					UserID string `json:"user_id"`
				} `json:"metadata"`
				System []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"system"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(gotBody, &parsed); err != nil {
				t.Fatalf("unmarshal cloaked body: %v\nbody=%s", err, gotBody)
			}
			if parsed.Model != model {
				t.Fatalf("model = %q, want %q", parsed.Model, model)
			}
			if !strings.Contains(parsed.Metadata.UserID, accountUUID) || strings.Contains(parsed.Metadata.UserID, callerUUID) || strings.Contains(parsed.Metadata.UserID, "caller-device") {
				t.Fatalf("metadata.user_id not rebound to pooled account UUID: %s", parsed.Metadata.UserID)
			}
			if len(parsed.System) < 2 || !strings.HasPrefix(parsed.System[0].Text, "x-anthropic-billing-header:") || strings.Contains(parsed.System[0].Text, "cch=00000;") || !strings.Contains(parsed.System[0].Text, "cch=") {
				t.Fatalf("billing CCH header missing or unsigned: %+v", parsed.System)
			}
			if parsed.System[1].Text != "client instructions" {
				t.Fatalf("caller system prompt was relocated or altered: %+v", parsed.System)
			}
			if len(parsed.Messages) != 1 || parsed.Messages[0].Content != "hi" {
				t.Fatalf("messages unexpectedly mutated: %+v", parsed.Messages)
			}
			if len(parsed.Tools) != 1 || parsed.Tools[0].Name != "custom_tool" {
				t.Fatalf("native Claude tool unexpectedly aliased: %+v", parsed.Tools)
			}

			// Wire header casing applied on egress request.
			rawHeaders := map[string][]string(request.Header)
			if got := rawHeaders["anthropic-version"]; len(got) != 1 || got[0] != "2023-06-01" {
				t.Fatalf("missing wire-cased anthropic-version: %v", request.Header)
			}
			if _, canonical := rawHeaders["Anthropic-Version"]; canonical {
				t.Fatalf("canonical Anthropic-Version should be replaced by wire casing: %v", request.Header)
			}
			betaVals := rawHeaders["anthropic-beta"]
			if len(betaVals) != 1 {
				t.Fatalf("missing wire-cased anthropic-beta: %v", request.Header)
			}
			if strings.Contains(betaVals[0], "refused-beta") {
				t.Fatalf("suppressed beta leaked in anthropic-beta: %q", betaVals[0])
			}
			if !strings.Contains(betaVals[0], "new-beta") || !strings.Contains(betaVals[0], claude.OAuthBeta) {
				t.Fatalf("expected betas missing from anthropic-beta: %q", betaVals[0])
			}
			if got := request.Header.Get("User-Agent"); got != "claude-cli/2.1.346 (external, cli)" {
				t.Fatalf("User-Agent = %q", got)
			}
			if got := request.Header.Get("Authorization"); got != "Bearer provider" {
				t.Fatalf("Authorization = %q", got)
			}
			if got := request.Header.Get("X-Future"); got != "keep" {
				t.Fatalf("X-Future = %q", got)
			}
			for _, key := range []string{"Cookie", "X-Api-Key", "X-Olp-Code-Model", "X-Forwarded-For", "X-Cursor-Checksum", "X-Cline-Task-Id", "X-Litellm-Api-Key", "X-Openrouter-Title"} {
				if request.Header.Get(key) != "" {
					t.Errorf("%s leaked", key)
				}
			}
		})
	}
}

func TestFingerprintConfigClaudeAdapter(t *testing.T) {
	for _, tc := range []struct {
		name    string
		profile cloak.Profile
		order   func(string, string) []string
	}{
		{"cloaked with order", cloak.ProfileClaudeCodeCLI, cloak.ClaudeWireHeaderOrder},
		{"cloaked nil order", cloak.ProfileClaudeCodeCLI, nil},
		{"native ProfileNone nil order", cloak.ProfileNone, nil},
		{"empty profile nil order", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := fingerprintConfig(code.AdapterClaude, tc.profile, tc.order, true)
			if cfg.Profile != egress.ProfileClaudeCodeNodeTLS {
				t.Fatalf("Profile = %q, want %q", cfg.Profile, egress.ProfileClaudeCodeNodeTLS)
			}
			if cfg.HeaderOrderKey != "claude-code-cli" {
				t.Fatalf("HeaderOrderKey = %q, want %q", cfg.HeaderOrderKey, "claude-code-cli")
			}
			if cfg.HeaderOrder == nil {
				t.Fatal("HeaderOrder = nil, want non-nil")
			}
			if len(cfg.HeaderOrder(http.MethodPost, "/v1/messages")) == 0 {
				t.Fatal("HeaderOrder returned empty slice")
			}
		})
	}
}

func TestNativeNonClaudeMessagesSanitizationAndBetaGuard(t *testing.T) {
	adapters := []code.Adapter{
		code.AdapterOpenCodeGo,
		code.AdapterKimiCode,
		code.AdapterZAICoding,
		code.AdapterQwenTokenPlan,
		code.AdapterMiniMaxPlan,
		code.AdapterOpenDesignGo,
	}
	for _, adapterID := range adapters {
		t.Run(string(adapterID), func(t *testing.T) {
			f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now())
			vendor, ok := adapter.Lookup(adapterID)
			if !ok {
				t.Fatalf("missing adapter %q", adapterID)
			}
			endpoint, ok := vendor.Endpoint("v1/messages")
			if !ok {
				t.Fatalf("adapter %q missing v1/messages endpoint", adapterID)
			}
			a := &codeAttempt{attemptSpec: attemptSpec{
				adapter:      vendor.Adapter,
				endpoint:     endpoint,
				forwarder:    f,
				cloakProfile: cloak.ProfileNone,
				upstreamHost: "upstream.example.test",
				auth:         code.Authorization{Headers: http.Header{"Authorization": {"Bearer key"}, "Anthropic-Beta": {"auth-refused-beta", "auth-ok-beta"}}},
			}}
			if !a.usesAnthropicBetas() {
				t.Fatalf("usesAnthropicBetas() = false for native %q Messages, want true", adapterID)
			}

			// Non-Messages protocol on the same adapter should return false.
			if chatEndpoint, hasChat := vendor.Endpoint("v1/chat/completions"); hasChat {
				chatAttempt := *a
				chatAttempt.endpoint = chatEndpoint
				if chatAttempt.usesAnthropicBetas() {
					t.Fatalf("usesAnthropicBetas() = true for %q Chat, want false", adapterID)
				}
			}

			// Record refused betas from upstream 400 and verify both caller and auth betas are filtered.
			f.cloakEngine().RecordBetaRefusal(a.upstreamKey(), http.StatusBadRequest, []byte("unsupported beta header(s): caller-refused-beta, auth-refused-beta"))

			r := httptest.NewRequest(http.MethodPost, "http://olp/code/team/v1/messages", nil)
			r.Header = http.Header{
				"User-Agent":               {"opencode/1.19.6"},
				"Anthropic-Version":        {"2023-06-01"},
				"Anthropic-Beta":           {"caller-ok-beta, caller-refused-beta"},
				"X-Cursor-Checksum":        {"cursor-leak"},
				"X-Cline-Task-Id":          {"cline-leak"},
				"X-Litellm-Api-Key":        {"litellm-leak"},
				"X-Claude-Code-Session-Id": {"claude-leak"},
				"Originator":               {"codex-leak"},
			}
			out, err := a.cloakRequest(r, codePayload{body: []byte(`{"model":"m"}`), rawBody: true}, false, false)
			if err != nil {
				t.Fatalf("cloakRequest: %v", err)
			}
			for _, leaked := range []string{"X-Cursor-Checksum", "X-Cline-Task-Id", "X-Litellm-Api-Key", "X-Claude-Code-Session-Id", "Originator"} {
				if out.Headers.Get(leaked) != "" {
					t.Errorf("%s leaked on %q native pass-through", leaked, adapterID)
				}
			}
			if got := out.Headers.Get("Anthropic-Version"); got != "2023-06-01" {
				t.Fatalf("Anthropic-Version = %q, want 2023-06-01", got)
			}
			gotBeta := out.Headers.Get("Anthropic-Beta")
			if strings.Contains(gotBeta, "caller-refused-beta") || strings.Contains(gotBeta, "auth-refused-beta") {
				t.Fatalf("refused beta leaked: %q", gotBeta)
			}
			if !strings.Contains(gotBeta, "caller-ok-beta") || !strings.Contains(gotBeta, "auth-ok-beta") {
				t.Fatalf("expected betas missing: %q", gotBeta)
			}
		})
	}
}

func TestNativeNonClaudeMessagesBillingHeaderStripping(t *testing.T) {
	const billing = `x-anthropic-billing-header: cc_version=2.1.346.abc; cc_entrypoint=cli; cch=a1b2c;`
	adapters := []code.Adapter{
		code.AdapterOpenCodeGo,
		code.AdapterKimiCode,
		code.AdapterZAICoding,
		code.AdapterQwenTokenPlan,
		code.AdapterMiniMaxPlan,
		code.AdapterOpenDesignGo,
	}

	for _, adapterID := range adapters {
		t.Run(string(adapterID), func(t *testing.T) {
			f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now())
			vendor, ok := adapter.Lookup(adapterID)
			if !ok {
				t.Fatalf("missing adapter %q", adapterID)
			}
			endpoint, ok := vendor.Endpoint("v1/messages")
			if !ok {
				t.Fatalf("adapter %q missing v1/messages endpoint", adapterID)
			}
			a := &codeAttempt{attemptSpec: attemptSpec{
				adapter:      vendor.Adapter,
				endpoint:     endpoint,
				forwarder:    f,
				model:        "public",
				publicModel:  "public",
				nativeClient: adapter.ClientClaudeCode,
				cloakProfile: cloak.ProfileNone,
				upstreamHost: "127.0.0.1",
				config:       routing.Configuration{Identity: config.Identity[string]{Endpoint: "http://127.0.0.1"}},
				auth:         code.Authorization{Headers: http.Header{"Authorization": {"Bearer key"}}},
			}}

			t.Run("string system", func(t *testing.T) {
				body := []byte(`{"model":"public","max_tokens":16,"system":"` + billing + `\nclient instructions","messages":[{"role":"user","content":"hi"}]}`)
				r := httptest.NewRequest(http.MethodPost, "http://olp/code/team/v1/messages", bytes.NewReader(body))
				r.Header = http.Header{"Content-Type": {"application/json"}, "Content-Length": {"999"}, "User-Agent": {"claude-cli/2.1.346"}}

				out, err := a.cloakRequest(r, codePayload{body: body, rawBody: true}, false, false)
				if err != nil {
					t.Fatalf("cloakRequest: %v", err)
				}
				if bytes.Contains(out.Body, []byte("x-anthropic-billing-header")) {
					t.Fatalf("billing header leaked: %s", out.Body)
				}
				if out.Headers.Get("Content-Length") != "" {
					t.Fatalf("stale Content-Length kept: %q", out.Headers.Get("Content-Length"))
				}
				var parsed struct {
					System string `json:"system"`
				}
				if err := json.Unmarshal(out.Body, &parsed); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if parsed.System != "client instructions" {
					t.Fatalf("system = %q, want %q", parsed.System, "client instructions")
				}
			})

			t.Run("array system", func(t *testing.T) {
				body := []byte(`{"model":"public","max_tokens":16,"system":[{"type":"text","text":"` + billing + `"},{"type":"text","text":"client instructions"}],"messages":[{"role":"user","content":"hi"}]}`)
				r := httptest.NewRequest(http.MethodPost, "http://olp/code/team/v1/messages", bytes.NewReader(body))
				r.Header = http.Header{"Content-Type": {"application/json"}, "Content-Length": {"999"}, "User-Agent": {"claude-cli/2.1.346"}}

				out, err := a.cloakRequest(r, codePayload{body: body, rawBody: true}, false, false)
				if err != nil {
					t.Fatalf("cloakRequest: %v", err)
				}
				if bytes.Contains(out.Body, []byte("x-anthropic-billing-header")) {
					t.Fatalf("billing header leaked: %s", out.Body)
				}
				if out.Headers.Get("Content-Length") != "" {
					t.Fatalf("stale Content-Length kept: %q", out.Headers.Get("Content-Length"))
				}
				var parsed struct {
					System []struct {
						Text string `json:"text"`
					} `json:"system"`
				}
				if err := json.Unmarshal(out.Body, &parsed); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if len(parsed.System) != 1 || parsed.System[0].Text != "client instructions" {
					t.Fatalf("system = %+v, want single client instructions block", parsed.System)
				}
			})

			t.Run("gzipped body with billing header", func(t *testing.T) {
				plain := []byte(`{"model":"public","max_tokens":16,"system":[{"type":"text","text":"` + billing + `"},{"type":"text","text":"keep"}],"messages":[{"role":"user","content":"hi"}]}`)
				raw := gzipBytes(t, plain)
				r := httptest.NewRequest(http.MethodPost, "http://olp/code/team/v1/messages", bytes.NewReader(raw))
				r.Header = http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}, "Content-Length": {"999"}, "User-Agent": {"claude-cli/2.1.346"}}

				payload := codePayload{body: raw, rawBody: true}
				out, err := a.cloakRequest(r, payload, false, false)
				if err != nil {
					t.Fatalf("cloakRequest: %v", err)
				}
				if out.Headers.Get("Content-Encoding") != "" {
					t.Fatalf("Content-Encoding = %q, want empty", out.Headers.Get("Content-Encoding"))
				}
				if out.Headers.Get("Content-Length") != "" {
					t.Fatalf("Content-Length = %q, want empty", out.Headers.Get("Content-Length"))
				}
				req, err := buildCodeHTTPRequest(t.Context(), r, a, payload, out, false, true)
				if err != nil {
					t.Fatalf("buildCodeHTTPRequest: %v", err)
				}
				defer func() { _ = req.Body.Close() }()
				gotBody, err := io.ReadAll(req.Body)
				if err != nil {
					t.Fatalf("read body: %v", err)
				}
				if req.Header.Get("Content-Encoding") != "" {
					t.Fatalf("request Content-Encoding = %q, want empty", req.Header.Get("Content-Encoding"))
				}
				if req.ContentLength != int64(len(gotBody)) {
					t.Fatalf("request ContentLength = %d, want %d", req.ContentLength, len(gotBody))
				}
				if bytes.Contains(gotBody, []byte("x-anthropic-billing-header")) {
					t.Fatalf("billing header leaked: %s", gotBody)
				}
				var parsed struct {
					System []struct {
						Text string `json:"text"`
					} `json:"system"`
				}
				if err := json.Unmarshal(gotBody, &parsed); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if len(parsed.System) != 1 || parsed.System[0].Text != "keep" {
					t.Fatalf("system = %+v, want single keep block", parsed.System)
				}
			})

			t.Run("clean gzipped pass-through", func(t *testing.T) {
				plain := []byte(`{"model":"public","max_tokens":16,"system":"client instructions","messages":[{"role":"user","content":"hi"}]}`)
				raw := gzipBytes(t, plain)
				r := httptest.NewRequest(http.MethodPost, "http://olp/code/team/v1/messages", bytes.NewReader(raw))
				r.Header = http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}, "User-Agent": {"claude-cli/2.1.346"}}

				out, err := a.cloakRequest(r, codePayload{body: raw, rawBody: true}, false, false)
				if err != nil {
					t.Fatalf("cloakRequest: %v", err)
				}
				if !bytes.Equal(out.Body, raw) {
					t.Fatalf("clean gzipped body was modified")
				}
				if out.Headers.Get("Content-Encoding") != "gzip" {
					t.Fatalf("Content-Encoding = %q, want gzip", out.Headers.Get("Content-Encoding"))
				}
			})

			t.Run("malformed json fallback", func(t *testing.T) {
				body := []byte(`{"model":"public","system":"` + billing)
				r := httptest.NewRequest(http.MethodPost, "http://olp/code/team/v1/messages", bytes.NewReader(body))
				r.Header = http.Header{"Content-Type": {"application/json"}, "User-Agent": {"claude-cli/2.1.346"}}

				out, err := a.cloakRequest(r, codePayload{body: body, rawBody: true}, false, false)
				if err != nil {
					t.Fatalf("cloakRequest: %v", err)
				}
				if !bytes.Equal(out.Body, body) {
					t.Fatalf("malformed body unexpectedly modified: %q", out.Body)
				}
			})

			t.Run("unsupported content-encoding error", func(t *testing.T) {
				body := []byte(`{"model":"public"}`)
				r := httptest.NewRequest(http.MethodPost, "http://olp/code/team/v1/messages", bytes.NewReader(body))
				r.Header = http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"unsupported-enc"}, "User-Agent": {"claude-cli/2.1.346"}}

				if _, err := a.cloakRequest(r, codePayload{body: body, rawBody: true}, false, false); err == nil {
					t.Fatal("expected error for unsupported Content-Encoding, got nil")
				}
			})
		})
	}
}

func TestBuildCodeHTTPRequestClaudeWireHeaderCasing(t *testing.T) {
	f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now())
	vendor, _ := adapter.Lookup(code.AdapterClaude)
	endpoint, _ := vendor.Endpoint("v1/messages")
	a := &codeAttempt{attemptSpec: attemptSpec{
		adapter:   code.AdapterClaude,
		endpoint:  endpoint,
		forwarder: f,
		config:    routing.Configuration{Identity: config.Identity[string]{Endpoint: "http://127.0.0.1"}},
	}}
	r := httptest.NewRequest(http.MethodPost, "http://olp/code/team/v1/messages", nil)
	cloaked := cloak.CloakedRequest{
		Headers: http.Header{
			"Anthropic-Beta":    {"oauth-2025-04-20"},
			"Anthropic-Version": {"2023-06-01"},
			"X-Stainless-Os":    {"MacOS"},
			"X-App":             {"cli"},
		},
		Body: []byte(`{"model":"m"}`),
	}
	req, err := buildCodeHTTPRequest(t.Context(), r, a, codePayload{body: cloaked.Body}, cloaked, false, true)
	if err != nil {
		t.Fatal(err)
	}
	for canonical, wireKey := range map[string]string{
		"Anthropic-Beta":    "anthropic-beta",
		"Anthropic-Version": "anthropic-version",
		"X-Stainless-Os":    "X-Stainless-OS",
		"X-App":             "x-app",
	} {
		if _, hasCanonical := req.Header[canonical]; hasCanonical {
			t.Errorf("canonical key %q should have been rewritten to %q", canonical, wireKey)
		}
		if len(req.Header[wireKey]) == 0 {
			t.Errorf("wire key %q missing from request headers: %v", wireKey, req.Header)
		}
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
