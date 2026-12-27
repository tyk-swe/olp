package upstream

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func TestDecodeToolResultAcceptsTextAndMedia(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte("bytes"))
	cases := []struct {
		name          string
		raw           string
		wantMediaType string
		wantMimeType  string
		wantTextAnn   string
		wantTextMeta  string
		wantMediaAnn  string
		wantMediaMeta string
		wantTopMeta   string
	}{
		{
			name:          "text_and_media",
			raw:           `{"content":[{"type":"text","text":"hello"},{"type":"image","data":"` + data + `","mimeType":"image/png"}],"structuredContent":{"ok":true}}`,
			wantMediaType: "image",
			wantMimeType:  "image/png",
		},
		{
			name: "meta_and_annotations",
			raw: `{
				"content": [
					{
						"type": "text",
						"text": "hello",
						"annotations": { "audience": ["user"], "priority": 0.5 },
						"_meta": { "source": "upstream" }
					},
					{
						"type": "image",
						"data": "` + data + `",
						"mimeType": "image/png",
						"annotations": null,
						"_meta": { "trace": "abc" }
					}
				],
				"structuredContent": { "ok": true },
				"_meta": {
					"olp.attempt_id": "att_1",
					"olp.dispatch_id": "disp_1",
					"olp.toolset_id": "ts_1",
					"olp.toolset_revision_id": "tsr_1"
				}
			}`,
			wantMediaType: "image",
			wantMimeType:  "image/png",
			wantTextAnn:   `{"audience":["user"],"priority":0.5}`,
			wantTextMeta:  `{"source":"upstream"}`,
			wantMediaMeta: `{"trace":"abc"}`,
			wantTopMeta:   `{"olp.attempt_id":"att_1","olp.dispatch_id":"disp_1","olp.toolset_id":"ts_1","olp.toolset_revision_id":"tsr_1"}`,
		},
		{
			name: "audio_meta_and_annotations",
			raw: `{
				"content": [
					{
						"type": "text",
						"text": "hello"
					},
					{
						"type": "audio",
						"data": "` + data + `",
						"mimeType": "audio/wav",
						"annotations": { "audience": ["assistant"], "priority": 1 },
						"_meta": { "codec": "pcm" }
					}
				],
				"_meta": { "vendor.trace": "tr_audio" }
			}`,
			wantMediaType: "audio",
			wantMimeType:  "audio/wav",
			wantMediaAnn:  `{"audience":["assistant"],"priority":1}`,
			wantMediaMeta: `{"codec":"pcm"}`,
			wantTopMeta:   `{"vendor.trace":"tr_audio"}`,
		},
		{
			name:          "null_top_level_meta_and_content_meta",
			raw:           `{"content":[{"type":"text","text":"hello","_meta":null},{"type":"image","data":"` + data + `","mimeType":"image/png"}],"structuredContent":null,"_meta":null}`,
			wantMediaType: "image",
			wantMimeType:  "image/png",
		},
	}
	assertRawJSON := func(t *testing.T, label string, got json.RawMessage, want string) {
		t.Helper()
		if want == "" {
			if got != nil {
				t.Fatalf("%s = %s, want nil", label, got)
			}
			return
		}
		var gotVal, wantVal any
		if err := json.Unmarshal(got, &gotVal); err != nil {
			t.Fatalf("unmarshal %s (%s): %v", label, got, err)
		}
		if err := json.Unmarshal([]byte(want), &wantVal); err != nil {
			t.Fatalf("unmarshal want %s (%s): %v", label, want, err)
		}
		gotNorm, _ := json.Marshal(gotVal)
		wantNorm, _ := json.Marshal(wantVal)
		if string(gotNorm) != string(wantNorm) {
			t.Fatalf("%s = %s, want %s", label, gotNorm, wantNorm)
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := decodeToolResult(json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("decodeToolResult: %v", err)
			}
			if len(result.Content) != 2 || result.Content[0].Text != "hello" || result.Content[1].Type != tc.wantMediaType || result.Content[1].Data != data || result.Content[1].MimeType != tc.wantMimeType {
				t.Fatalf("result = %+v", result)
			}
			if result.IsError {
				t.Fatal("result marked as error")
			}
			assertRawJSON(t, "content[0].Annotations", result.Content[0].Annotations, tc.wantTextAnn)
			assertRawJSON(t, "content[0].Meta", result.Content[0].Meta, tc.wantTextMeta)
			assertRawJSON(t, "content[1].Annotations", result.Content[1].Annotations, tc.wantMediaAnn)
			assertRawJSON(t, "content[1].Meta", result.Content[1].Meta, tc.wantMediaMeta)
			assertRawJSON(t, "result.Meta", result.Meta, tc.wantTopMeta)

			marshaled, err := json.Marshal(result)
			if err != nil {
				t.Fatalf("json.Marshal(result): %v", err)
			}
			var rawTop map[string]json.RawMessage
			if err := json.Unmarshal(marshaled, &rawTop); err != nil {
				t.Fatalf("unmarshal marshaled result: %v", err)
			}
			if _, hasTopMeta := rawTop["_meta"]; hasTopMeta != (tc.wantTopMeta != "") {
				t.Fatalf("marshaled top-level _meta present=%t, want %t (raw=%s)", hasTopMeta, tc.wantTopMeta != "", marshaled)
			}
			var rawContent []map[string]json.RawMessage
			if err := json.Unmarshal(rawTop["content"], &rawContent); err != nil {
				t.Fatalf("unmarshal marshaled content: %v", err)
			}
			checks := []struct {
				idx  int
				key  string
				want string
			}{
				{0, "annotations", tc.wantTextAnn},
				{0, "_meta", tc.wantTextMeta},
				{1, "annotations", tc.wantMediaAnn},
				{1, "_meta", tc.wantMediaMeta},
			}
			for _, check := range checks {
				val, present := rawContent[check.idx][check.key]
				if present != (check.want != "") {
					t.Fatalf("content[%d].%s present=%t, want %t (raw=%s)", check.idx, check.key, present, check.want != "", marshaled)
				}
				if present {
					assertRawJSON(t, fmt.Sprintf("marshaled content[%d].%s", check.idx, check.key), val, check.want)
				}
			}

			roundTripped, err := decodeToolResult(marshaled)
			if err != nil {
				t.Fatalf("decodeToolResult(roundTripped): %v (raw=%s)", err, marshaled)
			}
			assertRawJSON(t, "roundTripped content[0].Annotations", roundTripped.Content[0].Annotations, tc.wantTextAnn)
			assertRawJSON(t, "roundTripped content[0].Meta", roundTripped.Content[0].Meta, tc.wantTextMeta)
			assertRawJSON(t, "roundTripped content[1].Annotations", roundTripped.Content[1].Annotations, tc.wantMediaAnn)
			assertRawJSON(t, "roundTripped content[1].Meta", roundTripped.Content[1].Meta, tc.wantMediaMeta)
			assertRawJSON(t, "roundTripped result.Meta", roundTripped.Meta, tc.wantTopMeta)
		})
	}
}

func TestDecodeToolResultRejections(t *testing.T) {
	cases := []string{
		`{}`,
		`{"content":null}`,
		`{"content":[{"type":"text"}]}`,
		`{"content":[{"type":"text","text":"x","data":"eA=="}]}`,
		`{"content":[{"type":"image","data":"not-base64!","mimeType":"image/png"}]}`,
		`{"content":[{"type":"image","data":"eA=="}]}`,
		`{"content":[{"type":"resource","text":"x"}]}`,
		`{"content":[],"structuredContent":[1,2]}`,
		`{"content":[],"unknown":true}`,
		`{"content":[],"_meta":[]}`,
		`{"content":[],"_meta":"bad"}`,
		`{"content":[],"_meta":123}`,
		`{"content":[],"_meta":true}`,
		`{"content":[{"type":"text","text":"x","annotations":[]}]}`,
		`{"content":[{"type":"text","text":"x","annotations":"bad"}]}`,
		`{"content":[{"type":"text","text":"x","_meta":[]}]}`,
		`{"content":[{"type":"text","text":"x","_meta":false}]}`,
		`{"content":[{"type":"text","text":"x","unknown":true}]}`,
	}
	for _, raw := range cases {
		if _, err := decodeToolResult(json.RawMessage(raw)); !errors.Is(err, ErrTransport) {
			t.Errorf("decodeToolResult(%s) err = %v, want ErrTransport", raw, err)
		}
	}
}

func TestDecodeResultRequiresMatchingReply(t *testing.T) {
	var out struct {
		Value string `json:"value"`
	}
	if err := decodeResult([]byte(`{"jsonrpc":"2.0","id":7,"result":{"value":"ok"}}`), 7, &out); err != nil || out.Value != "ok" {
		t.Fatalf("decodeResult = %v, %+v", err, out)
	}
	for _, raw := range []string{
		`{"jsonrpc":"2.0","id":8,"result":{"value":"ok"}}`,
		`{"jsonrpc":"2.0","id":7,"result":null}`,
		`{"jsonrpc":"1.0","id":7,"result":{"value":"ok"}}`,
		`{"id":7,"result":{"value":"ok"}}`,
		`{"jsonrpc":"2.0","id":7,"error":null}`,
		`{"jsonrpc":"2.0","id":7,"error":"bad"}`,
		`{"jsonrpc":"2.0","id":7,"error":[]}`,
		`{"jsonrpc":"2.0","id":7,"error":{"message":"missing code"}}`,
		`{"jsonrpc":"2.0","id":7,"error":{"code":1.5,"message":"float code"}}`,
		`{"jsonrpc":"2.0","id":7,"error":{"code":"-32602","message":"string code"}}`,
		`{"jsonrpc":"2.0","id":7,"error":{"code":-32602}}`,
		`{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":123}}`,
		`{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"bad","extra":true}}`,
	} {
		if err := decodeResult([]byte(raw), 7, &out); !errors.Is(err, ErrTransport) {
			t.Errorf("decodeResult(%s) err = %v, want ErrTransport", raw, err)
		}
	}
}

func TestDecodeResultReturnsTypedRPCError(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantCode int
		wantMsg  string
		wantData string
	}{
		{
			name:     "without_data",
			raw:      `{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"invalid params"}}`,
			wantCode: -32602,
			wantMsg:  "invalid params",
		},
		{
			name:     "with_object_data",
			raw:      `{"jsonrpc":"2.0","id":7,"error":{"code":-32001,"message":"quota exceeded","data":{"retry_after":5}}}`,
			wantCode: -32001,
			wantMsg:  "quota exceeded",
			wantData: `{"retry_after":5}`,
		},
		{
			name:     "with_scalar_data",
			raw:      `{"jsonrpc":"2.0","id":7,"error":{"code":-1,"message":"no","data":"detail"}}`,
			wantCode: -1,
			wantMsg:  "no",
			wantData: `"detail"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out struct {
				Value string `json:"value"`
			}
			err := decodeResult([]byte(tc.raw), 7, &out)
			rpcErr, ok := errors.AsType[*RPCError](err)
			if !ok {
				t.Fatalf("decodeResult err = %v, want *RPCError", err)
			}
			if errors.Is(err, ErrTransport) {
				t.Fatalf("typed *RPCError should not match ErrTransport")
			}
			if rpcErr.Code != tc.wantCode || rpcErr.Message != tc.wantMsg || string(rpcErr.Data) != tc.wantData {
				t.Fatalf("rpcErr = %+v, want code=%d message=%q data=%q", rpcErr, tc.wantCode, tc.wantMsg, tc.wantData)
			}
		})
	}
}

func TestDecodeToolResultAcceptsResourceAndResourceLink(t *testing.T) {
	blob := base64.StdEncoding.EncodeToString([]byte("binary-payload"))
	raw := `{
		"content": [
			{
				"type": "resource",
				"resource": {
					"uri": "file:///docs/readme.md",
					"mimeType": "text/markdown",
					"text": "# Hello",
					"_meta": { "source": "repo" }
				},
				"annotations": { "audience": ["assistant"], "priority": 0.8 },
				"_meta": { "trace": "r1" }
			},
			{
				"type": "resource",
				"resource": {
					"uri": "file:///assets/logo.bin",
					"mimeType": "application/octet-stream",
					"blob": "` + blob + `"
				}
			},
			{
				"type": "resource",
				"resource": {
					"uri": "file:///empty.txt",
					"text": ""
				}
			},
			{
				"type": "resource_link",
				"uri": "https://example.com/spec.pdf",
				"name": "spec.pdf",
				"title": "MCP Specification",
				"description": "Protocol specification",
				"mimeType": "application/pdf",
				"size": 0,
				"icons": [
					{
						"src": "https://example.com/icon.svg",
						"mimeType": "image/svg+xml",
						"sizes": ["any"],
						"theme": "light"
					}
				],
				"annotations": { "audience": ["user"] },
				"_meta": { "source": "catalog" }
			}
		]
	}`
	result, err := decodeToolResult(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("decodeToolResult: %v", err)
	}
	if len(result.Content) != 4 {
		t.Fatalf("len(result.Content) = %d, want 4", len(result.Content))
	}
	textRes := result.Content[0]
	if textRes.Type != "resource" || textRes.Resource == nil || textRes.Resource.URI != "file:///docs/readme.md" ||
		textRes.Resource.MimeType != "text/markdown" || textRes.Resource.Text == nil || *textRes.Resource.Text != "# Hello" ||
		textRes.Resource.Blob != nil || string(textRes.Resource.Meta) != `{ "source": "repo" }` ||
		string(textRes.Annotations) != `{ "audience": ["assistant"], "priority": 0.8 }` || string(textRes.Meta) != `{ "trace": "r1" }` {
		t.Fatalf("unexpected text resource: %+v", textRes)
	}
	blobRes := result.Content[1]
	if blobRes.Type != "resource" || blobRes.Resource == nil || blobRes.Resource.Blob == nil || *blobRes.Resource.Blob != blob || blobRes.Resource.Text != nil {
		t.Fatalf("unexpected blob resource: %+v", blobRes)
	}
	emptyRes := result.Content[2]
	if emptyRes.Type != "resource" || emptyRes.Resource == nil || emptyRes.Resource.Text == nil || *emptyRes.Resource.Text != "" {
		t.Fatalf("unexpected empty text resource: %+v", emptyRes)
	}
	link := result.Content[3]
	if link.Type != "resource_link" || link.URI != "https://example.com/spec.pdf" || link.Name != "spec.pdf" ||
		link.Title != "MCP Specification" || link.Description != "Protocol specification" || link.MimeType != "application/pdf" ||
		link.Size == nil || *link.Size != 0 || len(link.Icons) != 1 || link.Icons[0].Src != "https://example.com/icon.svg" ||
		link.Icons[0].Theme != "light" || !slices.Equal(link.Icons[0].Sizes, []string{"any"}) {
		t.Fatalf("unexpected resource_link: %+v", link)
	}

	marshaled, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal(result): %v", err)
	}
	roundTripped, err := decodeToolResult(marshaled)
	if err != nil {
		t.Fatalf("decodeToolResult(roundTripped): %v (raw=%s)", err, marshaled)
	}
	if len(roundTripped.Content) != 4 || roundTripped.Content[2].Resource.Text == nil || *roundTripped.Content[2].Resource.Text != "" ||
		roundTripped.Content[3].Size == nil || *roundTripped.Content[3].Size != 0 {
		t.Fatalf("round-trip lost fields: %+v", roundTripped)
	}
}

func TestDecodeToolResultRejectsMalformedResources(t *testing.T) {
	cases := []string{
		`{"content":[{"type":"resource"}]}`,
		`{"content":[{"type":"resource","resource":null}]}`,
		`{"content":[{"type":"resource","text":"x"}]}`,
		`{"content":[{"type":"resource","resource":{"uri":"","text":"x"}}]}`,
		`{"content":[{"type":"resource","resource":{"text":"x"}}]}`,
		`{"content":[{"type":"resource","resource":{"uri":"file:///a"}}]}`,
		`{"content":[{"type":"resource","resource":{"uri":"file:///a","text":"x","blob":"eA=="}}]}`,
		`{"content":[{"type":"resource","resource":{"uri":"file:///a","blob":"not-base64!"}}]}`,
		`{"content":[{"type":"resource","resource":{"uri":"file:///a","text":"x","_meta":[]}}]}`,
		`{"content":[{"type":"resource","resource":{"uri":"file:///a","text":"x","unknown":1}}]}`,
		`{"content":[{"type":"resource","uri":"file:///a","resource":{"uri":"file:///a","text":"x"}}]}`,
		`{"content":[{"type":"resource_link"}]}`,
		`{"content":[{"type":"resource_link","uri":"file:///a"}]}`,
		`{"content":[{"type":"resource_link","name":"a"}]}`,
		`{"content":[{"type":"resource_link","uri":"","name":"a"}]}`,
		`{"content":[{"type":"resource_link","uri":"file:///a","name":""}]}`,
		`{"content":[{"type":"resource_link","uri":"file:///a","name":"a","text":"bad"}]}`,
		`{"content":[{"type":"resource_link","uri":"file:///a","name":"a","size":-1}]}`,
		`{"content":[{"type":"resource_link","uri":"file:///a","name":"a","icons":[null]}]}`,
		`{"content":[{"type":"resource_link","uri":"file:///a","name":"a","icons":[{"src":""}]}]}`,
		`{"content":[{"type":"resource_link","uri":"file:///a","name":"a","icons":[{"src":"https://example.com/i.png","theme":"invalid"}]}]}`,
		`{"content":[{"type":"resource_link","uri":"file:///a","name":"a","icons":[{"src":"https://example.com/i.png","unknown":true}]}]}`,
		`{"content":[{"type":"resource_link","uri":"file:///a","name":"a","annotations":[]}]}`,
		`{"content":[{"type":"resource_link","uri":"file:///a","name":"a","_meta":"bad"}]}`,
		`{"content":[{"type":"text","text":"hi","uri":"file:///a"}]}`,
	}
	for _, raw := range cases {
		if _, err := decodeToolResult(json.RawMessage(raw)); !errors.Is(err, ErrTransport) {
			t.Errorf("decodeToolResult(%s) err = %v, want ErrTransport", raw, err)
		}
	}
}

func TestStreamableRPCErrorPropagationAndInitializeFallback(t *testing.T) {
	protocol := messages.SupportedProtocols()[0]
	policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}

	t.Run("initialize rpc error returns ErrTransport", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var request messages.Request
			_ = json.NewDecoder(r.Body).Decode(&request)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"bad init"}}`, request.ID)
		}))
		defer server.Close()
		if _, err := NewDialer(policy, nil)(t.Context(), server.URL, nil, TransportOptions{ClientName: "test", Timeout: time.Second}); !errors.Is(err, ErrTransport) {
			t.Fatalf("NewDialer err = %v, want ErrTransport", err)
		}
	})

	t.Run("initialize non-200 rpc error returns ErrTransport without recording session", func(t *testing.T) {
		var sawDelete bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				sawDelete = true
				w.WriteHeader(http.StatusNoContent)
				return
			}
			var request messages.Request
			_ = json.NewDecoder(r.Body).Decode(&request)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "session-should-not-stick")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"bad init"}}`, request.ID)
		}))
		defer server.Close()
		if _, err := NewDialer(policy, nil)(t.Context(), server.URL, nil, TransportOptions{ClientName: "test", Timeout: time.Second}); !errors.Is(err, ErrTransport) {
			t.Fatalf("NewDialer err = %v, want ErrTransport", err)
		}
		if sawDelete {
			t.Fatal("non-200 initialize recorded Mcp-Session-Id and triggered DELETE")
		}
	})

	t.Run("tools/call rpc error returns *RPCError", func(t *testing.T) {
		cases := []struct {
			name        string
			status      int
			contentType string
			code        int
			message     string
			data        string
		}{
			{
				name:        "http_200",
				status:      http.StatusOK,
				contentType: "application/json",
				code:        -32602,
				message:     "missing field",
				data:        `{"field":"query"}`,
			},
			{
				name:        "http_400",
				status:      http.StatusBadRequest,
				contentType: "application/json",
				code:        -32602,
				message:     "invalid arguments",
				data:        `{"field":"query"}`,
			},
			{
				name:        "http_404",
				status:      http.StatusNotFound,
				contentType: "application/json; charset=utf-8",
				code:        -32601,
				message:     "tool not found",
			},
			{
				name:        "http_429",
				status:      http.StatusTooManyRequests,
				contentType: "application/json",
				code:        -32001,
				message:     "rate limited",
				data:        `{"retry_after":5}`,
			},
			{
				name:        "http_500",
				status:      http.StatusInternalServerError,
				contentType: "application/json",
				code:        -32603,
				message:     "internal error",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var request messages.Request
					_ = json.NewDecoder(r.Body).Decode(&request)
					switch request.Method {
					case "initialize":
						w.Header().Set("Content-Type", "application/json")
						_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
					case "notifications/initialized":
						w.WriteHeader(http.StatusAccepted)
					case "tools/call":
						w.Header().Set("Content-Type", tc.contentType)
						w.WriteHeader(tc.status)
						if tc.data != "" {
							_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%q,"data":%s}}`, request.ID, tc.code, tc.message, tc.data)
						} else {
							_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%q}}`, request.ID, tc.code, tc.message)
						}
					}
				}))
				defer server.Close()
				peer, err := NewDialer(policy, nil)(t.Context(), server.URL, nil, TransportOptions{ClientName: "test", Timeout: time.Second})
				if err != nil {
					t.Fatal(err)
				}
				defer peer.Close(t.Context())
				_, err = peer.CallTool(t.Context(), "lookup", json.RawMessage(`{}`))
				rpcErr, ok := errors.AsType[*RPCError](err)
				if !ok || errors.Is(err, ErrTransport) || rpcErr.Code != tc.code || rpcErr.Message != tc.message || string(rpcErr.Data) != tc.data {
					t.Fatalf("CallTool err = %v, want *RPCError(code=%d message=%q data=%q)", err, tc.code, tc.message, tc.data)
				}
			})
		}
	})

	t.Run("tools/call non-200 invalid or non-error bodies return ErrTransport", func(t *testing.T) {
		cases := []struct {
			name        string
			status      int
			contentType string
			body        func(requestID json.RawMessage) string
		}{
			{
				name:        "plain_text",
				status:      http.StatusBadRequest,
				contentType: "text/plain",
				body:        func(json.RawMessage) string { return "bad request" },
			},
			{
				name:        "wrong_id",
				status:      http.StatusBadRequest,
				contentType: "application/json",
				body: func(json.RawMessage) string {
					return `{"jsonrpc":"2.0","id":999,"error":{"code":-32602,"message":"wrong id"}}`
				},
			},
			{
				name:        "result_payload_on_non_200",
				status:      http.StatusInternalServerError,
				contentType: "application/json",
				body: func(id json.RawMessage) string {
					return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"unexpected"}]}}`, id)
				},
			},
			{
				name:        "malformed_error_object",
				status:      http.StatusBadRequest,
				contentType: "application/json",
				body: func(id json.RawMessage) string {
					return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":"bad","message":"not an int"}}`, id)
				},
			},
			{
				name:        "oversized_body",
				status:      http.StatusBadRequest,
				contentType: "application/json",
				body: func(id json.RawMessage) string {
					return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":%q}}`, id, strings.Repeat("a", (1<<20)+1))
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var request messages.Request
					_ = json.NewDecoder(r.Body).Decode(&request)
					switch request.Method {
					case "initialize":
						w.Header().Set("Content-Type", "application/json")
						_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
					case "notifications/initialized":
						w.WriteHeader(http.StatusAccepted)
					case "tools/call":
						w.Header().Set("Content-Type", tc.contentType)
						w.WriteHeader(tc.status)
						_, _ = io.WriteString(w, tc.body(request.ID))
					}
				}))
				defer server.Close()
				peer, err := NewDialer(policy, nil)(t.Context(), server.URL, nil, TransportOptions{ClientName: "test", Timeout: time.Second})
				if err != nil {
					t.Fatal(err)
				}
				defer peer.Close(t.Context())
				_, err = peer.CallTool(t.Context(), "lookup", json.RawMessage(`{}`))
				if !errors.Is(err, ErrTransport) {
					t.Fatalf("CallTool err = %v, want ErrTransport", err)
				}
			})
		}
	})
}

func TestStdioToolCallReadsPastNotifications(t *testing.T) {
	t.Parallel()
	const replies = `{"jsonrpc":"2.0","method":"notifications/message","params":{"level":"info","data":"working"}}
{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}
{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"done"}]}}
`
	requests, err := os.CreateTemp(t.TempDir(), "requests")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := (&mcpsdk.IOTransport{Reader: io.NopCloser(strings.NewReader(replies)), Writer: requests}).Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	client := transport{wire: &streamTransport{connection: conn, gate: make(chan struct{}, 1)}}
	defer client.Close(t.Context())
	result, err := client.CallTool(t.Context(), "lookup", json.RawMessage(`{}`))
	if err != nil || len(result.Content) != 1 || result.Content[0].Text != "done" || !client.ListChanged() {
		t.Fatalf("stdio reply or notification lost: result=%+v changed=%t error=%v", result, client.ListChanged(), err)
	}
}

func TestToolContentMarshalOmitsForeignFields(t *testing.T) {
	text, err := json.Marshal(ToolContent{Type: "text", Text: "hi", Data: "eA==", MimeType: "image/png"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if string(text) != `{"type":"text","text":"hi"}` {
		t.Fatalf("text content = %s", text)
	}
	media, err := json.Marshal(ToolContent{Type: "audio", Text: "hi", Data: "eA==", MimeType: "audio/wav"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if string(media) != `{"type":"audio","data":"eA==","mimeType":"audio/wav"}` {
		t.Fatalf("media content = %s", media)
	}
}

func TestStreamableSessionLifecycle(t *testing.T) {
	for _, callFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("call_fails=%t", callFails), func(t *testing.T) {
			requests := make(chan string, 8)
			protocol := messages.SupportedProtocols()[0]
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer credential" {
					t.Error("upstream credential was not forwarded")
				}
				if r.Method == http.MethodDelete {
					requests <- "delete"
					if r.Header.Get("Mcp-Session-Id") != "session" || r.Header.Get("MCP-Protocol-Version") != protocol {
						t.Error("session cleanup lost its protocol or binding")
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				var request messages.Request
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !request.Valid() {
					t.Errorf("invalid request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				requests <- request.Method
				if request.Method != "initialize" && (r.Header.Get("Mcp-Session-Id") != "session" || r.Header.Get("MCP-Protocol-Version") != protocol) {
					t.Error("request lost its negotiated session")
				}
				w.Header().Set("Content-Type", "application/json")
				switch request.Method {
				case "initialize":
					w.Header().Set("Mcp-Session-Id", "session")
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
				case "notifications/initialized":
					if len(request.ID) != 0 || len(request.Params) != 0 {
						t.Error("initialized notification acquired an ID or parameters")
					}
					w.WriteHeader(http.StatusAccepted)
				case "tools/list":
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[]}}\n\n", request.ID)
				case "tools/call":
					if callFails {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"done"}]}}`, request.ID)
				default:
					t.Errorf("unexpected method %s", request.Method)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
			dialer := NewPooledDialer(policy, nil, nil)
			defer func() { _ = dialer.Close(t.Context()) }()
			peer, err := dialer.Dial(t.Context(), server.URL, []byte("credential"), TransportOptions{ClientName: "test", Timeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			closePeer := sync.OnceFunc(func() { peer.Close(t.Context()) })
			defer closePeer()
			listing, err := peer.ListTools(t.Context(), "")
			if err != nil || listing.Tools == nil || !peer.ListChanged() || peer.Protocol() != protocol {
				t.Fatalf("catalog or negotiated session was lost: %+v, %v", listing, err)
			}
			result, err := peer.CallTool(t.Context(), "lookup", json.RawMessage(`{}`))
			if callFails && !errors.Is(err, ErrTransport) || !callFails && (err != nil || len(result.Content) != 1 || result.Content[0].Text != "done") {
				t.Fatalf("unexpected call result: %+v, %v", result, err)
			}
			closePeer()
			if err := dialer.Drain(t.Context()); err != nil {
				t.Fatalf("drain: %v", err)
			}
			close(requests)
			observed := slices.Collect(func(yield func(string) bool) {
				for method := range requests {
					if !yield(method) {
						return
					}
				}
			})
			if !slices.Equal(observed, []string{"initialize", "notifications/initialized", "tools/list", "tools/call", "delete"}) {
				t.Fatalf("session requests were retried or reordered: %v", observed)
			}
		})
	}
}

func TestStreamableRepliesPreserveSSEFraming(t *testing.T) {
	for _, framing := range []struct {
		name, prefix, newline string
	}{
		{"lf", "", "\n"},
		{"crlf", "", "\r\n"},
		{"cr", "", "\r"},
		{"bom", "\ufeff", "\n"},
	} {
		t.Run(framing.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request messages.Request
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("invalid request: %v", err)
					return
				}
				switch request.Method {
				case "initialize":
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, messages.SupportedProtocols()[0])
				case "notifications/initialized":
					w.WriteHeader(http.StatusAccepted)
				case "tools/call":
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "%sdata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}%s%s", framing.prefix, framing.newline, framing.newline)
					_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,%sdata: \"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}%s%s", request.ID, framing.newline, framing.newline, framing.newline)
				default:
					t.Errorf("unexpected method %s", request.Method)
				}
			}))
			defer server.Close()
			policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
			peer, err := NewDialer(policy, nil)(t.Context(), server.URL, nil, TransportOptions{ClientName: "test", Timeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close(t.Context())
			result, err := peer.CallTool(t.Context(), "lookup", json.RawMessage(`{}`))
			if err != nil || len(result.Content) != 1 || result.Content[0].Text != "done" || !peer.ListChanged() {
				t.Fatalf("SSE reply or notification was lost: result=%+v changed=%t error=%v", result, peer.ListChanged(), err)
			}
		})
	}
}

func TestDecodeToolResultRejectsTrailingTokens(t *testing.T) {
	if _, err := decodeToolResult(json.RawMessage(`{"content":[]} {"content":[]}`)); err == nil {
		t.Fatal("decodeToolResult accepted trailing JSON object")
	}
}

func TestStreamableConnectionReuse(t *testing.T) {
	protocol := messages.SupportedProtocols()[0]

	t.Run("NewDialer", func(t *testing.T) {
		var newConns atomic.Int64
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var request messages.Request
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch request.Method {
			case "initialize":
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"ok":true}`))
			case "tools/call":
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"ok"}]}}`, request.ID)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				newConns.Add(1)
			}
		}
		server.Start()
		defer server.Close()

		policy := &egress.Policy{
			AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
			PlainHTTPHosts:  []string{"127.0.0.1"},
		}
		dial := NewDialer(policy, nil)
		const calls = 5
		for i := range calls {
			peer, err := dial(t.Context(), server.URL, []byte("cred"), TransportOptions{
				ClientName: "test-reuse",
				Timeout:    2 * time.Second,
			})
			if err != nil {
				t.Fatalf("call %d dial: %v", i, err)
			}
			res, err := peer.CallTool(t.Context(), "echo", json.RawMessage(`{}`))
			if err != nil || len(res.Content) != 1 || res.Content[0].Text != "ok" {
				peer.Close(t.Context())
				t.Fatalf("call %d CallTool = (%+v, %v)", i, res, err)
			}
			peer.Close(t.Context())
		}
		if got := newConns.Load(); got != 1 {
			t.Fatalf("new TCP connections across %d consecutive dials = %d, want 1", calls, got)
		}
	})

	t.Run("NewPooledDialer_with_session_delete", func(t *testing.T) {
		var newConns atomic.Int64
		var deletes atomic.Int64
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"closed":true}`))
				deletes.Add(1)
				return
			}
			var request messages.Request
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch request.Method {
			case "initialize":
				w.Header().Set("Mcp-Session-Id", "session-reuse")
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"ok":true}`))
			case "tools/call":
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"ok"}]}}`, request.ID)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				newConns.Add(1)
			}
		}
		server.Start()
		defer server.Close()

		policy := &egress.Policy{
			AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
			PlainHTTPHosts:  []string{"127.0.0.1"},
		}
		dialer := NewPooledDialer(policy, nil, nil)
		defer func() { _ = dialer.Close(t.Context()) }()
		const calls = 5
		for i := range calls {
			peer, err := dialer.Dial(t.Context(), server.URL, []byte("cred"), TransportOptions{
				ClientName: "test-reuse",
				Timeout:    2 * time.Second,
			})
			if err != nil {
				t.Fatalf("call %d dial: %v", i, err)
			}
			res, err := peer.CallTool(t.Context(), "echo", json.RawMessage(`{}`))
			if err != nil || len(res.Content) != 1 || res.Content[0].Text != "ok" {
				peer.Close(t.Context())
				t.Fatalf("call %d CallTool = (%+v, %v)", i, res, err)
			}
			peer.Close(t.Context())
			if err := dialer.Drain(t.Context()); err != nil {
				t.Fatalf("call %d drain: %v", i, err)
			}
		}
		if got := deletes.Load(); got != calls {
			t.Fatalf("DELETE requests = %d, want %d", got, calls)
		}
		if got := newConns.Load(); got != 1 {
			t.Fatalf("new TCP connections across %d consecutive dials with DELETE = %d, want 1", calls, got)
		}
	})
}

func TestStreamableAsyncDeleteLatency(t *testing.T) {
	protocol := messages.SupportedProtocols()[0]
	type deleteHeaders struct {
		auth     string
		session  string
		protocol string
	}
	deleteObserved := make(chan deleteHeaders, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			select {
			case <-time.After(400 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			deleteObserved <- deleteHeaders{
				auth:     r.Header.Get("Authorization"),
				session:  r.Header.Get("Mcp-Session-Id"),
				protocol: r.Header.Get("MCP-Protocol-Version"),
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var request messages.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch request.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "session-slow-delete")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	dialer := NewPooledDialer(policy, nil, nil)
	defer func() { _ = dialer.Close(t.Context()) }()

	peer, err := dialer.Dial(t.Context(), server.URL, []byte("secret-token"), TransportOptions{
		ClientName: "test-latency",
		Timeout:    2 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	start := time.Now()
	peer.Close(t.Context())
	elapsed := time.Since(start)
	if elapsed >= 20*time.Millisecond {
		t.Fatalf("transport.Close took %v, want < 20ms", elapsed)
	}

	select {
	case got := <-deleteObserved:
		if got.auth != "Bearer secret-token" || got.session != "session-slow-delete" || got.protocol != protocol {
			t.Fatalf("async DELETE headers = %+v, want auth=%q session=%q protocol=%q", got, "Bearer secret-token", "session-slow-delete", protocol)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async DELETE request")
	}
	if err := dialer.Drain(t.Context()); err != nil {
		t.Fatalf("drain: %v", err)
	}
}

func TestStreamableAsyncDeleteQueueSaturation(t *testing.T) {
	protocol := messages.SupportedProtocols()[0]
	releaseDelete := make(chan struct{})
	deleteStarted := make(chan struct{}, 1)
	var deletesSeen atomic.Int64

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			if deletesSeen.Add(1) == 1 {
				close(deleteStarted)
			}
			select {
			case <-releaseDelete:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var request messages.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch request.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "session-sat")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	dialer := newDialer(policy, nil, dialerConfig{
		maxClients:      4,
		deleteWorkers:   1,
		deleteQueueSize: 2,
	})

	baseGoroutines := runtime.NumGoroutine()

	const total = 10
	for i := range total {
		peer, err := dialer.Dial(t.Context(), server.URL, nil, TransportOptions{
			ClientName: "test-sat",
			Timeout:    2 * time.Second,
		})
		if err != nil {
			close(releaseDelete)
			_ = dialer.Close(t.Context())
			t.Fatalf("dial %d: %v", i, err)
		}
		start := time.Now()
		peer.Close(t.Context())
		if elapsed := time.Since(start); elapsed >= 20*time.Millisecond {
			close(releaseDelete)
			_ = dialer.Close(t.Context())
			t.Fatalf("call %d Close blocked for %v, want < 20ms", i, elapsed)
		}
		if i == 0 {
			select {
			case <-deleteStarted:
			case <-time.After(2 * time.Second):
				close(releaseDelete)
				_ = dialer.Close(t.Context())
				t.Fatal("first DELETE worker did not start")
			}
		}
	}

	if dropped := dialer.DroppedDeletes(); dropped < total-3 {
		close(releaseDelete)
		_ = dialer.Close(t.Context())
		t.Fatalf("DroppedDeletes() = %d, want >= %d", dropped, total-3)
	}

	close(releaseDelete)
	if err := dialer.Close(t.Context()); err != nil {
		t.Fatalf("dialer.Close: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseGoroutines+2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("goroutine count after Close = %d, baseline = %d", runtime.NumGoroutine(), baseGoroutines)
}

func TestCertifyOptionsClosesLocalTransport(t *testing.T) {
	protocol := messages.SupportedProtocols()[0]
	var sawDelete atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			sawDelete.Store(true)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var request messages.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch request.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "certify-session")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"echo","description":"echo","inputSchema":{"type":"object"}}]}}`, request.ID)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	catalog, err := CertifyOptions(t.Context(), policy, server.URL, nil, TransportOptions{})
	if err != nil {
		t.Fatalf("CertifyOptions: %v", err)
	}
	if len(catalog.Tools) != 1 || catalog.Tools[0].Name != "echo" {
		t.Fatalf("unexpected catalog: %+v", catalog)
	}
	if !sawDelete.Load() {
		t.Fatal("CertifyOptions did not complete synchronous session DELETE before returning")
	}
}

func BenchmarkStreamableToolCall(b *testing.B) {
	for _, deleteDelay := range []time.Duration{0, 20 * time.Millisecond} {
		b.Run(fmt.Sprintf("delete_delay=%s", deleteDelay), func(b *testing.B) {
			protocol := messages.SupportedProtocols()[0]
			var newConns atomic.Int64
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					if deleteDelay > 0 {
						select {
						case <-time.After(deleteDelay):
						case <-r.Context().Done():
							return
						}
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				var request messages.Request
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch request.Method {
				case "initialize":
					w.Header().Set("Mcp-Session-Id", "bench-session")
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
				case "notifications/initialized":
					w.WriteHeader(http.StatusAccepted)
				case "tools/call":
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"ok"}]}}`, request.ID)
				default:
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					newConns.Add(1)
				}
			}
			server.Start()
			defer server.Close()

			policy := &egress.Policy{
				AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
				PlainHTTPHosts:  []string{"127.0.0.1"},
			}
			dialer := NewPooledDialer(policy, nil, nil)
			defer func() { _ = dialer.Close(b.Context()) }()
			latencies := make([]time.Duration, 0, b.N)

			b.ResetTimer()
			for range b.N {
				start := time.Now()
				peer, err := dialer.Dial(b.Context(), server.URL, []byte("cred"), TransportOptions{
					ClientName: "bench",
					Timeout:    5 * time.Second,
				})
				if err != nil {
					b.Fatal(err)
				}
				if _, err := peer.CallTool(b.Context(), "echo", json.RawMessage(`{}`)); err != nil {
					peer.Close(b.Context())
					b.Fatal(err)
				}
				peer.Close(b.Context())
				latencies = append(latencies, time.Since(start))
			}
			b.StopTimer()
			_ = dialer.Drain(b.Context())

			slices.Sort(latencies)
			p50 := latencies[len(latencies)/2]
			p95 := latencies[(len(latencies)*95)/100]
			b.ReportMetric(float64(p50.Microseconds()), "p50_us")
			b.ReportMetric(float64(p95.Microseconds()), "p95_us")
			b.ReportMetric(float64(newConns.Load()), "new_conns")
		})
	}
}
