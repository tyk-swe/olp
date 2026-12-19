//go:build qualification

package qualification_test

import (
	"bufio"
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	codewire "github.com/tyk-swe/olp/internal/code/wire"
)

const (
	vendorModel        = "fixture-model"
	vendorAnswer       = "hello from the fixture vendor"
	vendorInputTokens  = 4
	vendorOutputTokens = 6
	codexAccountID     = "acct-qualify"
	codexUserID        = "user-qualify"
	claudeToken        = "qualify-claude-subscription-token"
	zaiKey             = "qualify-zai-coding-plan-key-1"
	openCodeGoKey      = "qualify-opencode-go-key-1"
)

type vendorRequest struct {
	Model    string          `json:"model"`
	Stream   bool            `json:"stream"`
	Tools    []vendorTool    `json:"tools"`
	Input    json.RawMessage `json:"input"`
	Messages []vendorMessage `json:"messages"`
	Include  []string        `json:"include"`
	raw      []byte
}

func refuseVendor(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func decodeVendor(w http.ResponseWriter, r *http.Request, errBody string) (vendorRequest, bool) {
	var request vendorRequest
	raw, readErr := io.ReadAll(r.Body)
	body, decodeErr := codewire.Decode(raw, r.Header.Get("Content-Encoding"), codewire.MaxBody)
	if err := cmp.Or(readErr, decodeErr, json.Unmarshal(body, &request)); err != nil || request.Model != vendorModel {
		refuseVendor(w, http.StatusNotFound, errBody)
		return vendorRequest{}, false
	}
	request.raw = body
	return request, true
}

func bearer(r *http.Request) string {
	return r.Header.Get("Authorization")
}

func newVendorMux(codexToken string) *http.ServeMux {
	mux := http.NewServeMux()
	openAIError := `{"error":{"message":"unknown model","type":"invalid_request_error","code":"model_not_found"}}`
	badKey := `{"error":{"message":"bad key","type":"invalid_request_error","code":"invalid_api_key"}}`
	mux.HandleFunc("POST /inference/go/openai/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != "Bearer "+openCodeGoKey {
			refuseVendor(w, http.StatusUnauthorized, badKey)
			return
		}
		request, ok := decodeVendor(w, r, openAIError)
		if !ok {
			return
		}
		// The fixture uses a custom provider. Its own session must survive
		// dispatch without the project header added by compatibility shaping.
		if request.Stream && (r.Header.Get("X-Opencode-Session-Id") == "" || r.Header.Get("X-Opencode-Project") != "") {
			http.Error(w, "expected native OpenCode headers", http.StatusBadRequest)
			return
		}
		usage := fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}`, vendorInputTokens, vendorOutputTokens, vendorInputTokens+vendorOutputTokens)
		if !request.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":%s}`, vendorModel, vendorAnswer, usage)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n", vendorModel, vendorAnswer)
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":%s}\n\n", vendorModel, usage)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	responses := func(w http.ResponseWriter, r *http.Request) {
		token, account := codexToken, codexAccountID
		if r.URL.Path == "/api/v1/responses" {
			token, account = zaiKey, ""
		}
		if bearer(r) != "Bearer "+token || r.Header.Get("Chatgpt-Account-Id") != account {
			refuseVendor(w, http.StatusUnauthorized, badKey)
			return
		}
		request, ok := decodeVendor(w, r, openAIError)
		if !ok {
			return
		}
		if request.Stream && token == zaiKey && r.Header.Get("Originator") == "" {
			http.Error(w, "expected native Codex originator", http.StatusBadRequest)
			return
		}
		answer, toolCall := responsesToolLoop(request)
		if toolCall {
			writeResponsesToolCall(w, request.firstTool(), slices.Contains(request.Include, "reasoning.encrypted_content"))
			return
		}
		message := map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": answer, "annotations": []any{}}}}
		response := map[string]any{
			"id": "resp_fixture", "object": "response", "created_at": 1, "model": vendorModel, "status": "completed", "error": nil, "incomplete_details": nil,
			"output": []any{message},
			"usage":  map[string]int{"input_tokens": vendorInputTokens, "output_tokens": vendorOutputTokens, "total_tokens": vendorInputTokens + vendorOutputTokens},
		}
		if !request.Stream {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(response)
			return
		}
		created, _ := json.Marshal(map[string]any{"type": "response.created", "sequence_number": 0, "response": map[string]any{"id": "resp_fixture", "object": "response", "created_at": 1, "model": vendorModel, "status": "in_progress", "error": nil, "incomplete_details": nil, "output": []any{}, "usage": nil}})
		added, _ := json.Marshal(map[string]any{"type": "response.output_item.added", "sequence_number": 1, "output_index": 0, "item": map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}})
		part, _ := json.Marshal(map[string]any{"type": "response.content_part.added", "sequence_number": 2, "item_id": "msg_fixture", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
		delta, _ := json.Marshal(map[string]any{"type": "response.output_text.delta", "sequence_number": 3, "item_id": "msg_fixture", "output_index": 0, "content_index": 0, "delta": answer, "logprobs": []any{}})
		item, _ := json.Marshal(map[string]any{"type": "response.output_item.done", "sequence_number": 4, "output_index": 0, "item": message})
		terminal, _ := json.Marshal(map[string]any{"type": "response.completed", "sequence_number": 5, "response": response})
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "event: response.created\ndata: %s\n\nevent: response.output_item.added\ndata: %s\n\nevent: response.content_part.added\ndata: %s\n\nevent: response.output_text.delta\ndata: %s\n\nevent: response.output_item.done\ndata: %s\n\nevent: response.completed\ndata: %s\n\n", created, added, part, delta, item, terminal)
	}
	mux.HandleFunc("POST /backend-api/codex/responses", responses)
	mux.HandleFunc("POST /api/v1/responses", responses)
	messages := func(w http.ResponseWriter, r *http.Request) {
		token := zaiKey
		if r.URL.Path == "/v1/messages" {
			token = claudeToken
		}
		if bearer(r) != "Bearer "+token {
			refuseVendor(w, http.StatusUnauthorized, `{"type":"error","error":{"type":"authentication_error","message":"bad key"}}`)
			return
		}
		request, ok := decodeVendor(w, r, `{"type":"error","error":{"type":"not_found_error","message":"unknown model"}}`)
		if !ok {
			return
		}
		if request.Stream && token == zaiKey && r.Header.Get("X-Claude-Code-Session-Id") == "" {
			http.Error(w, "expected native Claude Code session", http.StatusBadRequest)
			return
		}
		answer, toolCall := messagesToolLoop(request)
		if toolCall {
			writeMessagesToolCall(w, request.firstTool())
			return
		}
		if !request.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"msg_fixture","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":%q}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":%d,"output_tokens":%d}}`, vendorModel, answer, vendorInputTokens, vendorOutputTokens)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"model\":%q,\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":%d,\"output_tokens\":0}}}\n\n", vendorModel, vendorInputTokens)
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		_, _ = fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", answer)
		_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		_, _ = fmt.Fprintf(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":%d}}\n\n", vendorOutputTokens)
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}
	mux.HandleFunc("POST /api/anthropic/v1/messages", messages)
	mux.HandleFunc("POST /v1/messages", messages)
	return mux
}

type vendorProxy struct {
	url   string
	roots string
}

type notifyConn struct {
	net.Conn
	done chan struct{}
	once sync.Once
}

func (c *notifyConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

type singleConnListener struct {
	conn *notifyConn
	used bool
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	if !l.used {
		l.used = true
		return l.conn, nil
	}
	<-l.conn.done
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error   { return nil }
func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

func newVendorProxy(t *testing.T, handler http.Handler) vendorProxy {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "qualification fixture ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	roots := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	certificates := map[string]tls.Certificate{}
	for i, host := range []string{"chatgpt.com", "api.z.ai", "opencode.ai", "api.anthropic.com"} {
		leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		leaf := &x509.Certificate{
			SerialNumber: big.NewInt(int64(i + 2)), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &leafKey.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		certificates[host] = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: leafKey}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			certificate, ok := certificates[hello.ServerName]
			if !ok {
				return nil, fmt.Errorf("no fixture certificate for %q", hello.ServerName)
			}
			return &certificate, nil
		},
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				reader := bufio.NewReader(conn)
				request, err := http.ReadRequest(reader)
				if err != nil || request.Method != http.MethodConnect {
					return
				}
				if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
					return
				}
				secured := tls.Server(conn, tlsConfig)
				if err := secured.Handshake(); err != nil {
					return
				}
				_ = http.Serve(&singleConnListener{conn: &notifyConn{Conn: secured, done: make(chan struct{})}}, handler)
			}(conn)
		}
	}()
	return vendorProxy{url: "http://" + listener.Addr().String(), roots: roots}
}
