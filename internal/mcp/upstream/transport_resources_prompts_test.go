package upstream

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func TestTransportCapabilitiesResourcesAndPrompts(t *testing.T) {
	t.Parallel()
	protocol := messages.SupportedProtocols()[0]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeResult := func(result any) {
			encoded, _ := json.Marshal(result)
			_ = json.NewEncoder(w).Encode(messages.Envelope{JSONRPC: "2.0", ID: req.ID, Result: encoded})
		}
		switch req.Method {
		case "initialize":
			writeResult(map[string]any{
				"protocolVersion": protocol,
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"resources": map[string]any{"subscribe": true},
					"prompts":   map[string]any{"listChanged": true},
				},
			})
		case "resources/list":
			writeResult(map[string]any{
				"resources": []map[string]any{
					{"uri": "file:///guide.md", "name": "guide.md", "mimeType": "text/markdown"},
				},
			})
		case "resources/templates/list":
			writeResult(map[string]any{
				"resourceTemplates": []map[string]any{
					{"uriTemplate": "file:///docs/{slug}.md", "name": "doc-template"},
				},
			})
		case "resources/read":
			writeResult(map[string]any{
				"contents": []map[string]any{
					{"uri": "file:///guide.md", "mimeType": "text/markdown", "text": "# Guide"},
				},
			})
		case "prompts/list":
			writeResult(map[string]any{
				"prompts": []map[string]any{
					{
						"name":        "summarize",
						"description": "Summarize text",
						"arguments":   []map[string]any{{"name": "topic", "required": true}},
					},
				},
			})
		case "prompts/get":
			writeResult(map[string]any{
				"description": "Summary prompt",
				"messages": []map[string]any{
					{
						"role":    "user",
						"content": map[string]any{"type": "text", "text": "Summarize MCP"},
					},
				},
			})
		default:
			http.Error(w, "unexpected method: "+req.Method, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")},
		PlainHTTPHosts:  []string{"127.0.0.1", "::1"},
	}
	dial := NewDialer(policy, nil)
	peer, err := dial(t.Context(), srv.URL, []byte("secret-token"), TransportOptions{
		ClientName: "test-client",
		Timeout:    5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer peer.Close(t.Context())

	caps := peer.Capabilities()
	if !caps.Tools || !caps.Resources || !caps.Prompts {
		t.Fatalf("Capabilities() = %+v, want all true", caps)
	}

	resList, err := peer.ListResources(t.Context(), "")
	if err != nil || len(resList.Resources) != 1 || resList.Resources[0].URI != "file:///guide.md" {
		t.Fatalf("ListResources = (%+v, %v)", resList, err)
	}
	tmplList, err := peer.ListResourceTemplates(t.Context(), "")
	if err != nil || len(tmplList.ResourceTemplates) != 1 || tmplList.ResourceTemplates[0].URITemplate != "file:///docs/{slug}.md" {
		t.Fatalf("ListResourceTemplates = (%+v, %v)", tmplList, err)
	}
	readRes, err := peer.ReadResource(t.Context(), "file:///guide.md")
	if err != nil || len(readRes.Contents) != 1 || readRes.Contents[0].Text == nil || *readRes.Contents[0].Text != "# Guide" {
		t.Fatalf("ReadResource = (%+v, %v)", readRes, err)
	}
	promptList, err := peer.ListPrompts(t.Context(), "")
	if err != nil || len(promptList.Prompts) != 1 || promptList.Prompts[0].Name != "summarize" {
		t.Fatalf("ListPrompts = (%+v, %v)", promptList, err)
	}
	promptRes, err := peer.GetPrompt(t.Context(), "summarize", map[string]string{"topic": "MCP"})
	if err != nil || len(promptRes.Messages) != 1 || promptRes.Messages[0].Content.Text != "Summarize MCP" {
		t.Fatalf("GetPrompt = (%+v, %v)", promptRes, err)
	}
}

func TestToolResultReflectsCredentialInBlobs(t *testing.T) {
	t.Parallel()
	cred := []byte("super-secret-bearer")
	leaked := base64.StdEncoding.EncodeToString([]byte("bin: super-secret-bearer"))
	safe := base64.StdEncoding.EncodeToString([]byte("bin: nothing"))
	for name, content := range map[string]func(string) ToolContent{
		"image": func(blob string) ToolContent { return ToolContent{Type: "image", Data: blob, MimeType: "image/png"} },
		"audio": func(blob string) ToolContent { return ToolContent{Type: "audio", Data: blob, MimeType: "audio/wav"} },
		"resource": func(blob string) ToolContent {
			return ToolContent{Type: "resource", Resource: &ResourceContents{URI: "file:///a", Blob: &blob}}
		},
	} {
		if !(ToolResult{Content: []ToolContent{content(leaked)}}).ReflectsCredential(cred) {
			t.Errorf("%s: base64 credential reflection was not detected", name)
		}
		if (ToolResult{Content: []ToolContent{content(safe)}}).ReflectsCredential(cred) {
			t.Errorf("%s: unexpected credential reflection", name)
		}
	}
}

func TestResourceAndPromptCredentialReflection(t *testing.T) {
	t.Parallel()
	cred := []byte("super-secret-bearer")
	leakedText := "leaked: super-secret-bearer"
	leakedBlob := base64.StdEncoding.EncodeToString([]byte("bin: super-secret-bearer"))
	safeText := "hello world"

	if !(ReadResourceResult{Contents: []ResourceContents{{URI: "file:///a", Text: &leakedText}}}).ReflectsCredential(cred) {
		t.Fatal("expected text credential reflection to be detected")
	}
	if !(ReadResourceResult{Contents: []ResourceContents{{URI: "file:///a", Blob: &leakedBlob}}}).ReflectsCredential(cred) {
		t.Fatal("expected base64 blob credential reflection to be detected")
	}
	if (ReadResourceResult{Contents: []ResourceContents{{URI: "file:///a", Text: &safeText}}}).ReflectsCredential(cred) {
		t.Fatal("unexpected credential reflection on safe resource")
	}
	if !(GetPromptResult{Messages: []PromptMessage{{Role: "user", Content: ToolContent{Type: "text", Text: leakedText}}}}).ReflectsCredential(cred) {
		t.Fatal("expected prompt text credential reflection to be detected")
	}
	if !(GetPromptResult{Messages: []PromptMessage{{Role: "user", Content: ToolContent{Type: "image", Data: leakedBlob, MimeType: "image/png"}}}}).ReflectsCredential(cred) {
		t.Fatal("expected prompt base64 data credential reflection to be detected")
	}
	if (GetPromptResult{Messages: []PromptMessage{{Role: "user", Content: ToolContent{Type: "text", Text: safeText}}}}).ReflectsCredential(cred) {
		t.Fatal("unexpected credential reflection on safe prompt")
	}
}
