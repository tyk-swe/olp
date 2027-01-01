package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/release"
)

type stubStreamableRuntime struct {
	auth            *authority.Authority
	rel             *release.Release
	authResourceErr error
	authMCPToolErr  error
}

func (r *stubStreamableRuntime) AuthenticateTaskCapability(context.Context, string) (*authority.Authority, error) {
	return nil, nil
}

func (r *stubStreamableRuntime) ReauthenticateDelegation(context.Context, string, string) (*authority.Authority, error) {
	return nil, nil
}

func (r *stubStreamableRuntime) Authenticate(string) (*authority.Authority, error) {
	return r.auth, nil
}

func (r *stubStreamableRuntime) Release() *release.Release { return r.rel }

func (r *stubStreamableRuntime) AuthorizeAgentResource(authority.Authority, string, string, string, string) error {
	return r.authResourceErr
}

func (r *stubStreamableRuntime) AuthorizeMCPTool(authority.Authority, string, string, string, string, string) error {
	return r.authMCPToolErr
}

type streamableSessionCommander struct {
	touchFields []any
	initReply   any
	initErr     error
	initCalls   int
}

func (c *streamableSessionCommander) Do(_ context.Context, args ...string) (any, error) {
	// session_touch.lua takes 2 keys (args[2] == "2"); session_initialize.lua takes 1 key (args[2] == "1").
	if len(args) >= 3 && args[2] == "2" {
		return c.touchFields, nil
	}
	c.initCalls++
	return c.initReply, c.initErr
}

func decodeRPCError(t *testing.T, recorder *httptest.ResponseRecorder) (messages.Envelope, rpcErrorData) {
	t.Helper()
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var env messages.Envelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope (%s): %v", recorder.Body.String(), err)
	}
	if env.Error == nil {
		t.Fatalf("expected JSON-RPC error, got %s", recorder.Body.String())
	}
	var data rpcErrorData
	if err := json.Unmarshal(env.Error.Data, &data); err != nil {
		t.Fatalf("decode error data (%s): %v", string(env.Error.Data), err)
	}
	return env, data
}

func testStreamableServer(t *testing.T, commander sessions.Commander) (*Server, authority.Authority) {
	t.Helper()
	project := "project-1"
	auth := authority.Authority{
		ID:             "key-1",
		InstallationID: "inst-1",
		ProjectID:      &project,
		Policy:         authority.KeyPolicy{Scopes: []string{"tools"}},
	}
	var store *sessions.Store
	if commander != nil {
		var err error
		store, err = sessions.New(commander, "test:streamable")
		if err != nil {
			t.Fatal(err)
		}
	}
	return New(ServerOptions{
		Runtime:  &stubStreamableRuntime{auth: &auth},
		Sessions: store,
	}), auth
}

func TestStreamableContentTypeValidation(t *testing.T) {
	t.Parallel()
	server, _ := testStreamableServer(t, nil)
	mux := http.NewServeMux()
	server.Register(mux)

	for _, tc := range []struct {
		name        string
		contentType []string
	}{
		{name: "missing", contentType: nil},
		{name: "empty", contentType: []string{""}},
		{name: "text plain", contentType: []string{"text/plain"}},
		{name: "event stream", contentType: []string{"text/event-stream"}},
		{name: "malformed", contentType: []string{"application/json; charset="}},
		{name: "duplicate headers", contentType: []string{"application/json", "text/plain"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
			for _, value := range tc.contentType {
				req.Header.Add("Content-Type", value)
			}
			req.Header.Set("Accept", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusUnsupportedMediaType, rec.Body.String())
			}
			env, data := decodeRPCError(t, rec)
			if env.Error.Code != rpcInvalidRequest || data.Code != "unsupported_media_type" {
				t.Fatalf("error = (%d, %q), want (%d, unsupported_media_type)", env.Error.Code, data.Code, rpcInvalidRequest)
			}
		})
	}
}

func TestStreamableAcceptNegotiation(t *testing.T) {
	t.Parallel()
	server, _ := testStreamableServer(t, nil)
	mux := http.NewServeMux()
	server.Register(mux)

	rejected := []struct {
		name   string
		accept []string
	}{
		{name: "event stream only", accept: []string{"text/event-stream"}},
		{name: "json q=0", accept: []string{"application/json;q=0"}},
		{name: "json q=0.000", accept: []string{"application/json; q=0.000"}},
		{name: "json q=0 overrides wildcard", accept: []string{"application/json;q=0, */*"}},
		{name: "wildcard then json q=0", accept: []string{"*/*, application/json;q=0"}},
		{name: "application wildcard q=0 overrides star", accept: []string{"application/*;q=0, */*;q=1"}},
		{name: "star q=0", accept: []string{"*/*;q=0"}},
		{name: "html only", accept: []string{"text/html, application/xml;q=0.9"}},
		{name: "invalid q above 1", accept: []string{"application/json;q=1.5"}},
		{name: "invalid q too many decimals", accept: []string{"application/json;q=0.1234"}},
		{name: "invalid q non-numeric", accept: []string{"application/json;q=abc"}},
		{name: "malformed media range", accept: []string{"not-a-media-type"}},
	}
	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
			req.Header.Set("Content-Type", "application/json")
			for _, value := range tc.accept {
				req.Header.Add("Accept", value)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusNotAcceptable {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusNotAcceptable, rec.Body.String())
			}
			env, data := decodeRPCError(t, rec)
			if env.Error.Code != rpcInvalidRequest || data.Code != "not_acceptable" {
				t.Fatalf("error = (%d, %q), want (%d, not_acceptable)", env.Error.Code, data.Code, rpcInvalidRequest)
			}
			if !strings.Contains(env.Error.Message, "application/json") {
				t.Fatalf("error message %q should mention application/json", env.Error.Message)
			}
		})
	}

	accepted := []struct {
		name        string
		contentType string
		accept      []string
	}{
		{name: "empty accept", contentType: "application/json", accept: nil},
		{name: "blank accept", contentType: "application/json", accept: []string{"   "}},
		{name: "json only", contentType: "application/json", accept: []string{"application/json"}},
		{name: "json with charset", contentType: "application/json; charset=utf-8", accept: []string{"application/json"}},
		{name: "standard streamable client", contentType: "application/json", accept: []string{"application/json, text/event-stream"}},
		{name: "event stream and weighted json", contentType: "application/json", accept: []string{"text/event-stream, application/json;q=0.5"}},
		{name: "application wildcard", contentType: "application/json", accept: []string{"application/*"}},
		{name: "full wildcard", contentType: "application/json", accept: []string{"*/*"}},
		{name: "json overrides star q=0", contentType: "application/json", accept: []string{"*/*;q=0, application/json;q=0.8"}},
		{name: "uppercase media type and q", contentType: "APPLICATION/JSON", accept: []string{"APPLICATION/JSON; Q=1.000"}},
		{name: "multiple accept headers", contentType: "application/json", accept: []string{"text/event-stream", "application/json"}},
		{name: "quoted param with comma", contentType: "application/json", accept: []string{`text/plain; note="a,b", application/json`}},
	}
	for _, tc := range accepted {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			// Pass through negotiation and hit missing session store (503) or auth (401) rather than 415/406.
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
			req.Header.Set("Content-Type", tc.contentType)
			for _, value := range tc.accept {
				req.Header.Add("Accept", value)
			}
			req.Header.Set("Authorization", "Bearer test-secret")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code == http.StatusUnsupportedMediaType || rec.Code == http.StatusNotAcceptable {
				t.Fatalf("unexpected negotiation rejection: status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("response Content-Type = %q, want application/json", got)
			}
		})
	}
}

func TestStreamableParseAndInvalidRequestErrorCodes(t *testing.T) {
	t.Parallel()
	server, _ := testStreamableServer(t, nil)
	mux := http.NewServeMux()
	server.Register(mux)

	for _, tc := range []struct {
		name     string
		body     string
		wantCode int
		wantData string
	}{
		{name: "malformed json", body: `{"jsonrpc":"2.0"`, wantCode: rpcParseError, wantData: "parse_error"},
		{name: "trailing garbage", body: `{"jsonrpc":"2.0","method":"ping"} trailing`, wantCode: rpcParseError, wantData: "parse_error"},
		{name: "wrong jsonrpc version", body: `{"jsonrpc":"1.0","id":1,"method":"ping"}`, wantCode: rpcInvalidRequest, wantData: "invalid_request"},
		{name: "batch array", body: `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, wantCode: rpcInvalidRequest, wantData: "invalid_request"},
		{name: "empty body", body: ``, wantCode: rpcInvalidRequest, wantData: "invalid_request"},
		{name: "hybrid request with result", body: `{"jsonrpc":"2.0","id":1,"method":"ping","result":{}}`, wantCode: rpcInvalidRequest, wantData: "invalid_request"},
		{name: "hybrid request with error", body: `{"jsonrpc":"2.0","id":1,"method":"ping","error":{"code":-32600,"message":"bad"}}`, wantCode: rpcInvalidRequest, wantData: "invalid_request"},
		{name: "hybrid notification with result", body: `{"jsonrpc":"2.0","method":"notifications/initialized","result":{}}`, wantCode: rpcInvalidRequest, wantData: "invalid_request"},
		{name: "hybrid notification with error", body: `{"jsonrpc":"2.0","method":"notifications/initialized","error":{"code":-32600,"message":"bad"}}`, wantCode: rpcInvalidRequest, wantData: "invalid_request"},
		{name: "response with params", body: `{"jsonrpc":"2.0","id":1,"params":{},"result":{}}`, wantCode: rpcInvalidRequest, wantData: "invalid_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusBadRequest, rec.Body.String())
			}
			env, data := decodeRPCError(t, rec)
			if env.Error.Code != tc.wantCode || data.Code != tc.wantData {
				t.Fatalf("error = (%d, %q), want (%d, %q)", env.Error.Code, data.Code, tc.wantCode, tc.wantData)
			}
		})
	}
}

func TestStreamableNotificationsInitializedHandshake(t *testing.T) {
	t.Parallel()

	makeTouchFields := func(auth authority.Authority) []any {
		// Mirror session_create.lua / persistence.go field layout for BindingOf(auth).
		// Use a temporary store + sessionReplySource to capture the exact binding fields.
		src := &sessionReplySource{}
		tmp, err := sessions.New(src, "test:capture")
		if err != nil {
			t.Fatal(err)
		}
		created, err := tmp.Create(t.Context(), sessions.Record{
			ID:                "sess-1",
			Binding:           sessions.BindingOf(auth),
			Protocol:          messages.SupportedProtocols()[0],
			ToolsetID:         "toolset-1",
			ToolsetRevisionID: "rev-1",
			ReleaseID:         "rel-1",
		})
		if err != nil || !created {
			t.Fatalf("capture session fields: created=%v err=%v", created, err)
		}
		return src.fields
	}

	t.Run("persisted returns 202", func(t *testing.T) {
		commander := &streamableSessionCommander{initReply: int64(1)}
		server, auth := testStreamableServer(t, commander)
		commander.touchFields = makeTouchFields(auth)

		mux := http.NewServeMux()
		server.Register(mux)

		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer test-secret")
		req.Header.Set("Mcp-Session-Id", "sess-1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusAccepted, rec.Body.String())
		}
		if commander.initCalls != 1 {
			t.Fatalf("initCalls = %d, want 1", commander.initCalls)
		}
	})

	t.Run("missing session returns 404", func(t *testing.T) {
		commander := &streamableSessionCommander{initReply: int64(0)}
		server, auth := testStreamableServer(t, commander)
		commander.touchFields = makeTouchFields(auth)

		mux := http.NewServeMux()
		server.Register(mux)

		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer test-secret")
		req.Header.Set("Mcp-Session-Id", "sess-1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusNotFound, rec.Body.String())
		}
		env, data := decodeRPCError(t, rec)
		if env.Error.Code != rpcInvalidRequest || data.Code != "session_not_found" {
			t.Fatalf("error = (%d, %q), want (%d, session_not_found)", env.Error.Code, data.Code, rpcInvalidRequest)
		}
	})

	t.Run("store error returns 503", func(t *testing.T) {
		commander := &streamableSessionCommander{initErr: errors.New("valkey timeout")}
		server, auth := testStreamableServer(t, commander)
		commander.touchFields = makeTouchFields(auth)

		mux := http.NewServeMux()
		server.Register(mux)

		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer test-secret")
		req.Header.Set("Mcp-Session-Id", "sess-1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
		}
		env, data := decodeRPCError(t, rec)
		if env.Error.Code != rpcServerError || data.Code != "session_unavailable" {
			t.Fatalf("error = (%d, %q), want (%d, session_unavailable)", env.Error.Code, data.Code, rpcServerError)
		}
	})
}

func TestStreamableGETRemainsMethodNotAllowed(t *testing.T) {
	t.Parallel()
	server, _ := testStreamableServer(t, nil)
	mux := http.NewServeMux()
	server.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer test-secret")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusMethodNotAllowed, rec.Body.String())
	}
	if allow := rec.Header().Get("Allow"); allow != "POST, DELETE" {
		t.Fatalf("Allow = %q, want POST, DELETE", allow)
	}
}

func TestStreamablePreInitPingAndParamsValidation(t *testing.T) {
	t.Parallel()

	digest := strings.Repeat("a", 64)
	liveAlias := ids.ToolAlias(testMCPLiveServerID, "lookup")
	protocol := messages.SupportedProtocols()[0]

	makeServer := func(t *testing.T, authResourceErr, authMCPToolErr error) *http.ServeMux {
		t.Helper()
		auth := testMCPAuthority()
		auth.Policy = authority.KeyPolicy{Scopes: []string{"tools"}}
		rel := newMixedToolsetRelease(t, []agent.Tool{
			{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "lookup", Alias: liveAlias},
		})

		src := &sessionReplySource{}
		tmp, err := sessions.New(src, "test:capture")
		if err != nil {
			t.Fatal(err)
		}
		created, err := tmp.Create(t.Context(), sessions.Record{
			ID:                "sess-1",
			Binding:           sessions.BindingOf(auth),
			Protocol:          protocol,
			ToolsetID:         testMCPToolsetID,
			ToolsetRevisionID: testMCPRevisionID,
			ReleaseID:         testMCPReleaseID,
			Initialized:       false,
		})
		if err != nil || !created {
			t.Fatalf("capture session fields: created=%v err=%v", created, err)
		}

		commander := &streamableSessionCommander{
			touchFields: src.fields,
			initReply:   int64(1),
		}
		store, err := sessions.New(commander, "test:streamable")
		if err != nil {
			t.Fatal(err)
		}
		server := New(ServerOptions{
			Runtime: &stubStreamableRuntime{
				auth:            &auth,
				rel:             rel,
				authResourceErr: authResourceErr,
				authMCPToolErr:  authMCPToolErr,
			},
			Sessions: store,
		})
		mux := http.NewServeMux()
		server.Register(mux)
		return mux
	}

	postMCP := func(mux *http.ServeMux, body, sessionID, protoVersion string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer test-secret")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		if protoVersion != "" {
			req.Header.Set("MCP-Protocol-Version", protoVersion)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	t.Run("uninitialized session allows ping", func(t *testing.T) {
		mux := makeServer(t, nil, nil)
		for _, tc := range []struct {
			name string
			body string
		}{
			{name: "omitted params", body: `{"jsonrpc":"2.0","id":1,"method":"ping"}`},
			{name: "empty object params", body: `{"jsonrpc":"2.0","id":2,"method":"ping","params":{}}`},
			{name: "empty array params", body: `{"jsonrpc":"2.0","id":3,"method":"ping","params":[]}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := postMCP(mux, tc.body, "sess-1", protocol)
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusOK, rec.Body.String())
				}
				var env messages.Envelope
				if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
					t.Fatalf("decode envelope (%s): %v", rec.Body.String(), err)
				}
				if env.Error != nil {
					t.Fatalf("unexpected error: %+v", env.Error)
				}
				if string(env.Result) != "{}" {
					t.Fatalf("result = %s, want {}", string(env.Result))
				}
			})
		}
	})

	t.Run("uninitialized ping still enforces session headers and authorization", func(t *testing.T) {
		mux := makeServer(t, nil, nil)

		rec := postMCP(mux, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "", protocol)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("missing session status = %d, want %d (%s)", rec.Code, http.StatusBadRequest, rec.Body.String())
		}
		env, data := decodeRPCError(t, rec)
		if env.Error.Code != rpcInvalidRequest || data.Code != "session_required" {
			t.Fatalf("missing session error = (%d, %q), want (%d, session_required)", env.Error.Code, data.Code, rpcInvalidRequest)
		}

		rec = postMCP(mux, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "sess-1", "1999-01-01")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("mismatched protocol status = %d, want %d (%s)", rec.Code, http.StatusBadRequest, rec.Body.String())
		}
		env, data = decodeRPCError(t, rec)
		if env.Error.Code != rpcInvalidRequest || data.Code != "protocol_version_mismatch" {
			t.Fatalf("mismatched protocol error = (%d, %q), want (%d, protocol_version_mismatch)", env.Error.Code, data.Code, rpcInvalidRequest)
		}

		deniedMux := makeServer(t, errors.New("denied"), errors.New("denied"))
		rec = postMCP(deniedMux, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "sess-1", protocol)
		if rec.Code != http.StatusOK {
			t.Fatalf("unauthorized ping status = %d, want %d (%s)", rec.Code, http.StatusOK, rec.Body.String())
		}
		env, data = decodeRPCError(t, rec)
		if env.Error.Code != rpcServerError || data.Code != "toolset_not_found" {
			t.Fatalf("unauthorized ping error = (%d, %q), want (%d, toolset_not_found)", env.Error.Code, data.Code, rpcServerError)
		}
	})

	t.Run("uninitialized session rejects non-ping methods", func(t *testing.T) {
		mux := makeServer(t, nil, nil)
		for _, tc := range []struct {
			name string
			body string
		}{
			{name: "tools/list", body: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`},
			{name: "tools/call", body: `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"lookup"}}`},
			{name: "unsupported method", body: `{"jsonrpc":"2.0","id":3,"method":"resources/list"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := postMCP(mux, tc.body, "sess-1", protocol)
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusOK, rec.Body.String())
				}
				env, data := decodeRPCError(t, rec)
				if env.Error.Code != rpcNotInitialized || data.Code != "session_not_initialized" {
					t.Fatalf("error = (%d, %q), want (%d, session_not_initialized)", env.Error.Code, data.Code, rpcNotInitialized)
				}
			})
		}
	})

	t.Run("primitive params rejected on ping and notifications", func(t *testing.T) {
		mux := makeServer(t, nil, nil)
		for _, tc := range []struct {
			name string
			body string
		}{
			{name: "ping null params", body: `{"jsonrpc":"2.0","id":1,"method":"ping","params":null}`},
			{name: "ping bool params", body: `{"jsonrpc":"2.0","id":1,"method":"ping","params":true}`},
			{name: "ping number params", body: `{"jsonrpc":"2.0","id":1,"method":"ping","params":42}`},
			{name: "ping string params", body: `{"jsonrpc":"2.0","id":1,"method":"ping","params":"bad"}`},
			{name: "notification initialized null params", body: `{"jsonrpc":"2.0","method":"notifications/initialized","params":null}`},
			{name: "notification initialized bool params", body: `{"jsonrpc":"2.0","method":"notifications/initialized","params":false}`},
			{name: "notification initialized number params", body: `{"jsonrpc":"2.0","method":"notifications/initialized","params":1}`},
			{name: "notification initialized string params", body: `{"jsonrpc":"2.0","method":"notifications/initialized","params":"bad"}`},
			{name: "other notification string params", body: `{"jsonrpc":"2.0","method":"notifications/cancelled","params":"bad"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := postMCP(mux, tc.body, "sess-1", protocol)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusBadRequest, rec.Body.String())
				}
				env, data := decodeRPCError(t, rec)
				if env.Error.Code != rpcInvalidRequest || data.Code != "invalid_request" {
					t.Fatalf("error = (%d, %q), want (%d, invalid_request)", env.Error.Code, data.Code, rpcInvalidRequest)
				}
			})
		}

		for _, tc := range []struct {
			name string
			body string
		}{
			{name: "notification empty object params", body: `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`},
			{name: "notification empty array params", body: `{"jsonrpc":"2.0","method":"notifications/cancelled","params":[]}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := postMCP(mux, tc.body, "sess-1", protocol)
				if rec.Code != http.StatusAccepted {
					t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusAccepted, rec.Body.String())
				}
			})
		}
	})
}
