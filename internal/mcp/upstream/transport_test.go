package upstream

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func TestDecodeToolResultAcceptsTextAndMedia(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte("bytes"))
	cases := []struct {
		name           string
		raw            string
		wantMediaType  string
		wantMimeType   string
		wantStructured string
		wantTextAnn    string
		wantTextMeta   string
		wantMediaAnn   string
		wantMediaMeta  string
		wantTopMeta    string
	}{
		{
			name:           "text_and_media",
			raw:            `{"content":[{"type":"text","text":"hello"},{"type":"image","data":"` + data + `","mimeType":"image/png"}],"structuredContent":{"ok":true}}`,
			wantMediaType:  "image",
			wantMimeType:   "image/png",
			wantStructured: `{"ok":true}`,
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
			wantMediaType:  "image",
			wantMimeType:   "image/png",
			wantStructured: `{"ok":true}`,
			wantTextAnn:    `{"audience":["user"],"priority":0.5}`,
			wantTextMeta:   `{"source":"upstream"}`,
			wantMediaMeta:  `{"trace":"abc"}`,
			wantTopMeta:    `{"olp.attempt_id":"att_1","olp.dispatch_id":"disp_1","olp.toolset_id":"ts_1","olp.toolset_revision_id":"tsr_1"}`,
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
			assertRawJSON(t, "result.StructuredContent", result.StructuredContent, tc.wantStructured)
			assertRawJSON(t, "result.Meta", result.Meta, tc.wantTopMeta)

			marshaled, err := json.Marshal(result)
			if err != nil {
				t.Fatalf("json.Marshal(result): %v", err)
			}
			var rawTop map[string]json.RawMessage
			if err := json.Unmarshal(marshaled, &rawTop); err != nil {
				t.Fatalf("unmarshal marshaled result: %v", err)
			}
			if structuredVal, hasStructured := rawTop["structuredContent"]; hasStructured != (tc.wantStructured != "") {
				t.Fatalf("marshaled structuredContent present=%t, want %t (raw=%s)", hasStructured, tc.wantStructured != "", marshaled)
			} else if hasStructured {
				assertRawJSON(t, "marshaled structuredContent", structuredVal, tc.wantStructured)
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
			assertRawJSON(t, "roundTripped result.StructuredContent", roundTripped.StructuredContent, tc.wantStructured)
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
		`{"content":[],"structuredContent":"bad"}`,
		`{"content":[],"_meta":[]}`,
		`{"content":[],"_meta":"bad"}`,
		`{"content":[],"_meta":123}`,
		`{"content":[],"_meta":true}`,
		`{"content":[{"type":"text","text":"x","annotations":[]}]}`,
		`{"content":[{"type":"text","text":"x","annotations":"bad"}]}`,
		`{"content":[{"type":"text","text":"x","_meta":[]}]}`,
		`{"content":[{"type":"text","text":"x","_meta":false}]}`,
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
			peer, err := NewDialer(policy, nil)(t.Context(), server.URL, []byte("credential"), TransportOptions{ClientName: "test", Timeout: time.Second})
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
	if _, err := decodeToolResult(json.RawMessage(`{"content":[]} {"content":[]}`)); !errors.Is(err, ErrTransport) {
		t.Fatalf("decodeToolResult trailing token err = %v, want ErrTransport", err)
	}
	if err := decodeRPCError(json.RawMessage(`{"code":-32602,"message":"bad"} {"extra":1}`)); !errors.Is(err, ErrTransport) {
		t.Fatalf("decodeRPCError trailing token err = %v, want ErrTransport", err)
	}
	if _, err := decodeReadResourceResult(json.RawMessage(`{"contents":[]} {"contents":[]}`)); !errors.Is(err, ErrTransport) {
		t.Fatalf("decodeReadResourceResult trailing token err = %v, want ErrTransport", err)
	}
	if _, err := decodeGetPromptResult(json.RawMessage(`{"messages":[]} {"messages":[]}`)); !errors.Is(err, ErrTransport) {
		t.Fatalf("decodeGetPromptResult trailing token err = %v, want ErrTransport", err)
	}
}

func TestDecodersAcceptUnknownExtensionFields(t *testing.T) {
	t.Run("rpc_error", func(t *testing.T) {
		var out struct {
			Value string `json:"value"`
		}
		err := decodeResult([]byte(`{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"bad","extra":true,"vendor":{"detail":1}}}`), 7, &out)
		rpcErr, ok := errors.AsType[*RPCError](err)
		if !ok || errors.Is(err, ErrTransport) {
			t.Fatalf("decodeResult err = %v, want *RPCError", err)
		}
		if rpcErr.Code != -32602 || rpcErr.Message != "bad" || rpcErr.Data != nil {
			t.Fatalf("rpcErr = %+v, want code=-32602 message=%q data=nil", rpcErr, "bad")
		}
	})

	t.Run("tool_result", func(t *testing.T) {
		raw := `{
			"content": [
				{
					"type": "text",
					"text": "hello",
					"unknown": true
				},
				{
					"type": "resource",
					"resource": {
						"uri": "file:///a",
						"text": "body",
						"unknown": 1
					},
					"vendorFlag": "ok"
				},
				{
					"type": "resource_link",
					"uri": "file:///b",
					"name": "b",
					"icons": [
						{
							"src": "https://example.com/i.png",
							"unknown": true
						}
					],
					"extensionField": 42
				}
			],
			"structuredContent": null,
			"unknown": true
		}`
		result, err := decodeToolResult(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("decodeToolResult: %v", err)
		}
		if len(result.Content) != 3 || result.Content[0].Text != "hello" || result.Content[1].Resource == nil || *result.Content[1].Resource.Text != "body" || result.Content[2].URI != "file:///b" {
			t.Fatalf("unexpected result: %+v", result)
		}
		if result.StructuredContent != nil {
			t.Fatalf("StructuredContent = %s, want nil", result.StructuredContent)
		}
	})

	t.Run("read_resource_result", func(t *testing.T) {
		raw := `{
			"contents": [
				{
					"uri": "file:///guide.md",
					"text": "# Guide",
					"vendorExt": "v1"
				}
			],
			"extraTopLevel": true
		}`
		result, err := decodeReadResourceResult(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("decodeReadResourceResult: %v", err)
		}
		if len(result.Contents) != 1 || result.Contents[0].URI != "file:///guide.md" || result.Contents[0].Text == nil || *result.Contents[0].Text != "# Guide" {
			t.Fatalf("unexpected ReadResourceResult: %+v", result)
		}
	})

	t.Run("get_prompt_result", func(t *testing.T) {
		raw := `{
			"description": "Summary prompt",
			"messages": [
				{
					"role": "user",
					"content": {
						"type": "text",
						"text": "Summarize MCP",
						"vendorContentExt": 123
					},
					"vendorMessageExt": true
				}
			],
			"extraTopLevel": {"nested": true}
		}`
		result, err := decodeGetPromptResult(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("decodeGetPromptResult: %v", err)
		}
		if result.Description != "Summary prompt" || len(result.Messages) != 1 || result.Messages[0].Role != "user" || result.Messages[0].Content.Text != "Summarize MCP" {
			t.Fatalf("unexpected GetPromptResult: %+v", result)
		}
	})

	t.Run("null_and_malformed_still_rejected", func(t *testing.T) {
		if err := decodeRPCError(json.RawMessage(`null`)); !errors.Is(err, ErrTransport) {
			t.Fatalf("decodeRPCError(null) err = %v, want ErrTransport", err)
		}
		if _, err := decodeToolResult(json.RawMessage(`null`)); !errors.Is(err, ErrTransport) {
			t.Fatalf("decodeToolResult(null) err = %v, want ErrTransport", err)
		}
		if _, err := decodeReadResourceResult(json.RawMessage(`null`)); !errors.Is(err, ErrTransport) {
			t.Fatalf("decodeReadResourceResult(null) err = %v, want ErrTransport", err)
		}
		if _, err := decodeGetPromptResult(json.RawMessage(`null`)); !errors.Is(err, ErrTransport) {
			t.Fatalf("decodeGetPromptResult(null) err = %v, want ErrTransport", err)
		}
	})
}

func TestStdioHandlesServerRequestsInline(t *testing.T) {
	t.Parallel()
	serverToClientR, serverToClientW := io.Pipe()
	clientToServerR, clientToServerW := io.Pipe()
	t.Cleanup(func() {
		_ = serverToClientR.Close()
		_ = serverToClientW.Close()
		_ = clientToServerR.Close()
		_ = clientToServerW.Close()
	})

	conn, err := (&mcpsdk.IOTransport{Reader: serverToClientR, Writer: clientToServerW}).Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	client := transport{wire: &streamTransport{connection: conn, gate: make(chan struct{}, 1)}}
	defer client.Close(t.Context())

	serverErr := make(chan error, 1)
	go func() {
		defer close(serverErr)
		reader := bufio.NewReader(clientToServerR)
		readEnvelope := func() (messages.Envelope, error) {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return messages.Envelope{}, err
			}
			var env messages.Envelope
			if err := json.Unmarshal(line, &env); err != nil {
				return messages.Envelope{}, err
			}
			return env, nil
		}

		// Read initial tools/call request.
		line, err := reader.ReadBytes('\n')
		if err != nil {
			serverErr <- fmt.Errorf("read tools/call: %w", err)
			return
		}
		var callReq messages.Request
		if err := json.Unmarshal(line, &callReq); err != nil || callReq.Method != "tools/call" {
			serverErr <- fmt.Errorf("unexpected client request %q: %v", line, err)
			return
		}

		steps := []struct {
			request  string
			wantID   string
			wantPing bool
		}{
			{`{"jsonrpc":"2.0","id":10,"method":"ping"}`, `10`, true},
			{`{"jsonrpc":"2.0","id":"srv-ping","method":"ping"}`, `"srv-ping"`, true},
			{`{"jsonrpc":"2.0","id":11,"method":"sampling/createMessage","params":{}}`, `11`, false},
			{`{"jsonrpc":"2.0","id":"srv-roots","method":"roots/list"}`, `"srv-roots"`, false},
		}
		for _, step := range steps {
			if _, err := io.WriteString(serverToClientW, step.request+"\n"); err != nil {
				serverErr <- fmt.Errorf("write server request: %w", err)
				return
			}
			reply, err := readEnvelope()
			if err != nil {
				serverErr <- fmt.Errorf("read reply for %s: %w", step.wantID, err)
				return
			}
			if reply.JSONRPC != "2.0" || string(reply.ID) != step.wantID {
				serverErr <- fmt.Errorf("reply header = %+v, want id=%s", reply, step.wantID)
				return
			}
			if step.wantPing {
				if reply.Error != nil || string(reply.Result) != "{}" {
					serverErr <- fmt.Errorf("ping reply = %+v, want result={} error=nil", reply)
					return
				}
			} else {
				if len(reply.Result) != 0 || reply.Error == nil || reply.Error.Code != jsonrpc.CodeMethodNotFound || reply.Error.Message != "Method not found" {
					serverErr <- fmt.Errorf("unsupported method reply = %+v, want -32601 Method not found", reply)
					return
				}
			}
		}

		if _, err := io.WriteString(serverToClientW, "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n"); err != nil {
			serverErr <- err
			return
		}
		if _, err := fmt.Fprintf(serverToClientW, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}\n", callReq.ID); err != nil {
			serverErr <- err
			return
		}
	}()

	result, err := client.CallTool(t.Context(), "lookup", json.RawMessage(`{}`))
	if err != nil || len(result.Content) != 1 || result.Content[0].Text != "done" || !client.ListChanged() {
		t.Fatalf("CallTool = (%+v, %v), listChanged=%t", result, err, client.ListChanged())
	}
	if err := <-serverErr; err != nil {
		t.Fatalf("server assertion failed: %v", err)
	}
}

func TestStreamableSSEHandlesServerRequestsInline(t *testing.T) {
	t.Parallel()
	protocol := messages.SupportedProtocols()[0]
	policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}

	t.Run("answers ping and unsupported methods across 200 202 204", func(t *testing.T) {
		type observedReply struct {
			envelope messages.Envelope
			auth     string
			session  string
			protocol string
		}
		replies := make(chan observedReply, 4)
		replyStatuses := []int{http.StatusAccepted, http.StatusOK, http.StatusNoContent}
		var replyCount atomic.Int32

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var probe struct {
				Method string `json:"method"`
			}
			_ = json.Unmarshal(raw, &probe)
			if probe.Method == "" {
				var env messages.Envelope
				if err := json.Unmarshal(raw, &env); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				idx := int(replyCount.Add(1)) - 1
				replies <- observedReply{
					envelope: env,
					auth:     r.Header.Get("Authorization"),
					session:  r.Header.Get("Mcp-Session-Id"),
					protocol: r.Header.Get("MCP-Protocol-Version"),
				}
				status := http.StatusAccepted
				if idx < len(replyStatuses) {
					status = replyStatuses[idx]
				}
				w.WriteHeader(status)
				return
			}

			var request messages.Request
			if err := json.Unmarshal(raw, &request); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch request.Method {
			case "initialize":
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Mcp-Session-Id", "session-123")
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/call":
				flusher, ok := w.(http.Flusher)
				if !ok {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)

				frames := []struct {
					payload  string
					wantID   string
					wantPing bool
				}{
					{`{"jsonrpc":"2.0","id":10,"method":"ping"}`, `10`, true},
					{`{"jsonrpc":"2.0","id":"srv-sampling","method":"sampling/createMessage","params":{}}`, `"srv-sampling"`, false},
					{`{"jsonrpc":"2.0","id":12,"method":"roots/list"}`, `12`, false},
				}
				for _, frame := range frames {
					_, _ = fmt.Fprintf(w, "data: %s\n\n", frame.payload)
					flusher.Flush()
					select {
					case got := <-replies:
						if got.auth != "Bearer credential" || got.session != "session-123" || got.protocol != protocol {
							t.Errorf("reply headers = (%q, %q, %q), want (Bearer credential, session-123, %q)", got.auth, got.session, got.protocol, protocol)
							return
						}
						if got.envelope.JSONRPC != "2.0" || string(got.envelope.ID) != frame.wantID {
							t.Errorf("reply envelope = %+v, want id=%s", got.envelope, frame.wantID)
							return
						}
						if frame.wantPing {
							if got.envelope.Error != nil || string(got.envelope.Result) != "{}" {
								t.Errorf("ping reply = %+v, want result={} error=nil", got.envelope)
								return
							}
						} else {
							if len(got.envelope.Result) != 0 || got.envelope.Error == nil || got.envelope.Error.Code != jsonrpc.CodeMethodNotFound || got.envelope.Error.Message != "Method not found" {
								t.Errorf("unsupported method reply = %+v, want -32601 Method not found", got.envelope)
								return
							}
						}
					case <-r.Context().Done():
						return
					}
				}
				_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
				_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}\n\n", request.ID)
				flusher.Flush()
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer server.Close()

		peer, err := NewDialer(policy, nil)(t.Context(), server.URL, []byte("credential"), TransportOptions{ClientName: "test", Timeout: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer peer.Close(t.Context())

		result, err := peer.CallTool(t.Context(), "lookup", json.RawMessage(`{}`))
		if err != nil || len(result.Content) != 1 || result.Content[0].Text != "done" || !peer.ListChanged() {
			t.Fatalf("CallTool = (%+v, %v), listChanged=%t", result, err, peer.ListChanged())
		}
		if got := replyCount.Load(); got != 3 {
			t.Fatalf("replyCount = %d, want 3", got)
		}
	})

	t.Run("reply POST failure returns ErrTransport", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			raw, _ := io.ReadAll(r.Body)
			var request messages.Request
			_ = json.Unmarshal(raw, &request)
			switch request.Method {
			case "":
				w.WriteHeader(http.StatusInternalServerError)
			case "initialize":
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/call":
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n\n")
				_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}\n\n", request.ID)
			}
		}))
		defer server.Close()

		peer, err := NewDialer(policy, nil)(t.Context(), server.URL, nil, TransportOptions{ClientName: "test", Timeout: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer peer.Close(t.Context())

		if _, err := peer.CallTool(t.Context(), "lookup", json.RawMessage(`{}`)); !errors.Is(err, ErrTransport) {
			t.Fatalf("CallTool err = %v, want ErrTransport", err)
		}
	})
}

func TestFinishTransportToolsCapabilityValidation(t *testing.T) {
	t.Parallel()
	protocol := messages.SupportedProtocols()[0]
	policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}

	cases := []struct {
		name         string
		capabilities string
		wantOK       bool
	}{
		{name: "false", capabilities: `{"tools":false}`, wantOK: false},
		{name: "array", capabilities: `{"tools":[]}`, wantOK: false},
		{name: "number", capabilities: `{"tools":0}`, wantOK: false},
		{name: "string", capabilities: `{"tools":"yes"}`, wantOK: false},
		{name: "null", capabilities: `{"tools":null}`, wantOK: false},
		{name: "omitted", capabilities: `{}`, wantOK: false},
		{name: "empty_object", capabilities: `{"tools":{}}`, wantOK: true},
		{name: "list_changed_object", capabilities: `{"tools":{"listChanged":true}}`, wantOK: true},
	}

	for _, tc := range cases {
		t.Run("http_"+tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				var request messages.Request
				_ = json.NewDecoder(r.Body).Decode(&request)
				switch request.Method {
				case "initialize":
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":%s}}`, request.ID, protocol, tc.capabilities)
				case "notifications/initialized":
					w.WriteHeader(http.StatusAccepted)
				}
			}))
			defer server.Close()

			peer, err := NewDialer(policy, nil)(t.Context(), server.URL, nil, TransportOptions{ClientName: "test", Timeout: time.Second})
			if tc.wantOK {
				if err != nil {
					t.Fatalf("NewDialer(%s) err = %v, want nil", tc.capabilities, err)
				}
				defer peer.Close(t.Context())
				if !peer.Capabilities().Tools {
					t.Fatalf("Capabilities().Tools = false, want true")
				}
			} else if !errors.Is(err, ErrTransport) {
				if peer != nil {
					peer.Close(t.Context())
				}
				t.Fatalf("NewDialer(%s) err = %v, want ErrTransport", tc.capabilities, err)
			}
		})

		t.Run("stdio_"+tc.name, func(t *testing.T) {
			replies := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":%q,"capabilities":%s}}`+"\n", protocol, tc.capabilities)
			requests, err := os.CreateTemp(t.TempDir(), "requests")
			if err != nil {
				t.Fatal(err)
			}
			conn, err := (&mcpsdk.IOTransport{Reader: io.NopCloser(strings.NewReader(replies)), Writer: requests}).Connect(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			peer, err := finishTransport(t.Context(), &transport{wire: &streamTransport{connection: conn, gate: make(chan struct{}, 1)}}, TransportOptions{ClientName: "test", Timeout: time.Second})
			if tc.wantOK {
				if err != nil {
					t.Fatalf("finishTransport(%s) err = %v, want nil", tc.capabilities, err)
				}
				defer peer.Close(t.Context())
				if !peer.Capabilities().Tools {
					t.Fatalf("Capabilities().Tools = false, want true")
				}
			} else if !errors.Is(err, ErrTransport) {
				if peer != nil {
					peer.Close(t.Context())
				}
				t.Fatalf("finishTransport(%s) err = %v, want ErrTransport", tc.capabilities, err)
			}
		})
	}
}

func TestServerRequestCapReturnsErrTransport(t *testing.T) {
	t.Parallel()

	t.Run("stdio", func(t *testing.T) {
		var buf strings.Builder
		for i := 1; i <= maxServerRequestsPerExchange+1; i++ {
			_, _ = fmt.Fprintf(&buf, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"method\":\"ping\"}\n", i)
		}
		buf.WriteString("{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}\n")

		requests, err := os.CreateTemp(t.TempDir(), "requests")
		if err != nil {
			t.Fatal(err)
		}
		conn, err := (&mcpsdk.IOTransport{Reader: io.NopCloser(strings.NewReader(buf.String())), Writer: requests}).Connect(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		client := transport{wire: &streamTransport{connection: conn, gate: make(chan struct{}, 1)}}
		defer client.Close(t.Context())

		if _, err := client.CallTool(t.Context(), "lookup", json.RawMessage(`{}`)); !errors.Is(err, ErrTransport) {
			t.Fatalf("CallTool err = %v, want ErrTransport", err)
		}
	})

	t.Run("streamable_http", func(t *testing.T) {
		protocol := messages.SupportedProtocols()[0]
		policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
		var replyCount atomic.Int32

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			raw, _ := io.ReadAll(r.Body)
			var request messages.Request
			_ = json.Unmarshal(raw, &request)
			switch request.Method {
			case "":
				replyCount.Add(1)
				w.WriteHeader(http.StatusAccepted)
			case "initialize":
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, protocol)
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/call":
				w.Header().Set("Content-Type", "text/event-stream")
				for i := 1; i <= maxServerRequestsPerExchange+1; i++ {
					_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%d,\"method\":\"ping\"}\n\n", i)
				}
				_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}\n\n", request.ID)
			}
		}))
		defer server.Close()

		peer, err := NewDialer(policy, nil)(t.Context(), server.URL, nil, TransportOptions{ClientName: "test", Timeout: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer peer.Close(t.Context())

		if _, err := peer.CallTool(t.Context(), "lookup", json.RawMessage(`{}`)); !errors.Is(err, ErrTransport) {
			t.Fatalf("CallTool err = %v, want ErrTransport", err)
		}
		if got := int(replyCount.Load()); got != maxServerRequestsPerExchange {
			t.Fatalf("replyCount = %d, want %d", got, maxServerRequestsPerExchange)
		}
	})
}
