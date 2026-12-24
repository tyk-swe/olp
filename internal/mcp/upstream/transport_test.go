package upstream

import (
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
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func TestDecodeToolResultAcceptsTextAndMedia(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte("bytes"))
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "text_and_media",
			raw:  `{"content":[{"type":"text","text":"hello"},{"type":"image","data":"` + data + `","mimeType":"image/png"}],"structuredContent":{"ok":true}}`,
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
		},
		{
			name: "null_top_level_meta_and_content_meta",
			raw:  `{"content":[{"type":"text","text":"hello","_meta":null},{"type":"image","data":"` + data + `","mimeType":"image/png"}],"structuredContent":null,"_meta":null}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := decodeToolResult(json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("decodeToolResult: %v", err)
			}
			if len(result.Content) != 2 || result.Content[0].Text != "hello" || result.Content[1].Data != data || result.Content[1].MimeType != "image/png" {
				t.Fatalf("result = %+v", result)
			}
			if result.IsError {
				t.Fatal("result marked as error")
			}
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
		`{"jsonrpc":"2.0","id":7,"error":{"code":-1,"message":"no"}}`,
		`{"jsonrpc":"2.0","id":7,"result":null}`,
		`{"jsonrpc":"1.0","id":7,"result":{"value":"ok"}}`,
		`{"id":7,"result":{"value":"ok"}}`,
	} {
		if err := decodeResult([]byte(raw), 7, &out); !errors.Is(err, ErrTransport) {
			t.Errorf("decodeResult(%s) err = %v, want ErrTransport", raw, err)
		}
	}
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
	if _, err := decodeToolResult(json.RawMessage(`{"content":[]} {"content":[]}`)); err == nil {
		t.Fatal("decodeToolResult accepted trailing JSON object")
	}
}
