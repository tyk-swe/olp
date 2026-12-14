package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
)

func (a *Agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		reject(w, http.StatusMethodNotAllowed)
		return
	}
	if !a.enter(r.Context()) {
		reject(w, http.StatusServiceUnavailable)
		return
	}
	defer a.leave()
	if r.URL.Path == "/fetch" {
		a.fetch(w, r)
		return
	}
	out, err := a.control(r)
	if errors.Is(err, errInvalid) {
		reject(w, http.StatusBadRequest)
		return
	}
	if err != nil {
		reject(w, http.StatusBadGateway)
		return
	}
	data, err := json.Marshal(out)
	if err != nil || len(data) > protocol.MaxResponse {
		reject(w, http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func reject(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"error":"runner request failed"}`)
}

func decode[T any](r *http.Request, limit int64) (T, bool) {
	var in T
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, limit))
	decoder.DisallowUnknownFields()
	ok := decoder.Decode(&in) == nil && errors.Is(decoder.Decode(new(json.RawMessage)), io.EOF)
	return in, ok
}

func (a *Agent) control(r *http.Request) (protocol.Snapshot, error) {
	switch r.URL.Path {
	case "/initialize":
		if in, ok := decode[protocol.Initialize](r, protocol.MaxResponse); ok {
			return a.initialize(r.Context(), in)
		}
	case "/command":
		if in, ok := decode[protocol.Command](r, protocol.MaxState); ok {
			return a.command(r.Context(), in, false)
		}
	case "/snapshot":
		if n, err := io.CopyN(io.Discard, r.Body, 1); n == 0 && errors.Is(err, io.EOF) {
			return a.snapshot(protocol.Result{})
		}
	}
	return protocol.Snapshot{}, errInvalid
}

func (a *Agent) fetch(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[protocol.Inference](r, 2*wire.MaxBody)
	if !ok || a.rpc == nil || !a.current.SignedIn || in.Identity == "" || in.Identity != a.identity {
		reject(w, http.StatusBadRequest)
		return
	}
	for _, m := range a.current.Models {
		if m.ID != in.Model || m.Protocol != in.Protocol {
			continue
		}
		res, err := fetchProvider(r.Context(), a.rpc, a.current, m, in.Session, r.Header, in.Body)
		if errors.Is(err, errExpired) {
			a.expire()
			reject(w, http.StatusUnauthorized)
			return
		}
		if err != nil {
			reject(w, http.StatusBadGateway)
			return
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode >= 400 {
			reject(w, res.StatusCode)
			return
		}
		w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
		w.WriteHeader(res.StatusCode)
		controller := http.NewResponseController(w)
		if controller.Flush() != nil {
			panic(http.ErrAbortHandler)
		}
		if _, err := io.Copy(flushingWriter{w, controller}, res.Body); err != nil {
			panic(http.ErrAbortHandler)
		}
		return
	}
	reject(w, http.StatusBadRequest)
}

type flushingWriter struct {
	writer     io.Writer
	controller *http.ResponseController
}

func (f flushingWriter) Write(data []byte) (int, error) {
	n, err := f.writer.Write(data)
	if err != nil {
		return n, err
	}
	return n, f.controller.Flush()
}

var gptVersion = regexp.MustCompile(`^gpt-([0-9]+)`)

func copilotResponses(id string) bool {
	match := gptVersion.FindStringSubmatch(id)
	if match == nil || strings.HasPrefix(id, "gpt-5-mini") {
		return false
	}
	version, err := strconv.Atoi(match[1])
	return err == nil && version >= 5
}

var geminiModelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func route(providerID string, m Model) (code.Protocol, string, string) {
	var base string
	switch m.NPM {
	case "@ai-sdk/google":
		if !geminiModelID.MatchString(m.APIID) {
			return "", "", ""
		}
		return code.ProtocolGemini, "/models/" + m.APIID, "https://generativelanguage.googleapis.com/v1beta"
	case "@ai-sdk/anthropic":
		return code.ProtocolMessages, "/messages", "https://api.anthropic.com/v1"
	case "@ai-sdk/google-vertex/anthropic":
		return code.ProtocolMessages, "/messages", ""
	case "@ai-sdk/openai":
		return code.ProtocolResponses, "/responses", "https://api.openai.com/v1"
	case "@ai-sdk/azure":
		return code.ProtocolResponses, "/responses", ""
	case "@ai-sdk/openai-compatible":
		base = ""
	case "@ai-sdk/github-copilot":
		base = "https://api.githubcopilot.com"
	case "@ai-sdk/xai":
		base = "https://api.x.ai/v1"
	case "@ai-sdk/mistral":
		base = "https://api.mistral.ai/v1"
	case "@ai-sdk/groq":
		base = "https://api.groq.com/openai/v1"
	case "@ai-sdk/deepseek":
		base = "https://api.deepseek.com/v1"
	default:
		return "", "", ""
	}
	copilot := m.NPM == "@ai-sdk/github-copilot" || strings.HasPrefix(providerID, "github-copilot")
	if copilot && copilotResponses(m.APIID) {
		return code.ProtocolResponses, "/responses", base
	}
	return code.ProtocolChat, "/chat/completions", base
}

func validBase(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(base, "?#\\") || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	return !strings.ContainsAny(u.Path, "{}?#\\") && u.RawPath == "" && (u.Path == "" || u.Path == "/" || path.Clean(u.Path) == strings.TrimSuffix(u.Path, "/"))
}

type loader struct {
	BaseURL string
	APIKey  string
	Headers map[string]json.RawMessage
	Fetch   bool
}

func (l loader) hasIdentity() bool {
	if l.Fetch || strings.TrimSpace(l.APIKey) != "" {
		return true
	}
	for name, value := range l.Headers {
		switch strings.ToLower(name) {
		case "authorization", "x-api-key", "api-key", "cookie", "x-goog-api-key":
			var text string
			if json.Unmarshal(value, &text) == nil && strings.TrimSpace(text) != "" {
				return true
			}
		}
	}
	return false
}

func endpoint(p Provider, m Model, l loader, stream bool) (string, error) {
	protocol, suffix, fallback := route(p.ID, m)
	base := cmp.Or(l.BaseURL, m.URL, p.API, fallback)
	if protocol == "" || protocol != m.Protocol || !validBase(base) {
		return "", errors.New("invalid provider route")
	}
	root := strings.TrimRight(base, "/")
	if protocol == code.ProtocolGemini {
		if stream {
			return root + suffix + ":streamGenerateContent?alt=sse", nil
		}
		return root + suffix + ":generateContent", nil
	}
	if protocol == code.ProtocolMessages && l.BaseURL != "" && strings.HasSuffix(strings.TrimRight(m.URL, "/"), "/v1") && !strings.HasSuffix(root, "/v1") {
		return root + "/v1" + suffix, nil
	}
	return root + suffix, nil
}

func requestHeaders(headers http.Header, surface code.Protocol) map[string]string {
	out := map[string]string{"content-type": "application/json"}
	for _, name := range protocol.ForwardHeaders {
		if v := headers.Get(name); v != "" && !strings.ContainsAny(v, "\r\n") {
			out[strings.ToLower(name)] = v
		}
	}
	if surface == code.ProtocolMessages && out["anthropic-version"] == "" {
		out["anthropic-version"] = "2023-06-01"
	}
	return out
}

func requestBody(p Provider, m Model, body []byte) ([]byte, error) {
	if !p.SignedIn || !slices.Contains(p.Models, m) {
		return nil, errors.New("model unavailable for this provider")
	}
	doc, err := oif.ParseJSON(body, oif.Limits{MaxBytes: wire.MaxBody})
	if err != nil {
		return nil, errors.New("invalid model request")
	}
	field, present := doc.Lookup("/model")
	if m.Protocol == code.ProtocolGemini && !present && doc.Root().Kind() == oif.Object {
		return body, nil
	}
	if id, ok := field.Text(); !ok || id != m.ID {
		return nil, errors.New("request model does not match provider model")
	}
	if m.Protocol == code.ProtocolGemini || m.APIID == m.ID {
		return body, nil
	}
	return wire.RewriteRequestModel(body, m.ID, m.APIID)
}

func fetchProvider(ctx context.Context, client rpc, p Provider, model Model, session string, headers http.Header, body []byte) (*http.Response, error) {
	payload, err := requestBody(p, model, body)
	if err != nil {
		return nil, err
	}
	l, err := accountCall[loader](ctx, client, "load", account{Provider: p.ID, Account: p.ID})
	if err != nil {
		return nil, err
	}
	if !l.hasIdentity() {
		return nil, errors.New("provider loader supplied no identity")
	}
	allowed := requestHeaders(headers, model.Protocol)
	target, err := endpoint(p, model, l, allowed["accept"] == "text/event-stream")
	if err != nil {
		return nil, err
	}
	res, err := client.Fetch(ctx, FetchRequest{
		Provider: p.ID, Account: p.ID, Model: model.ID, NPM: model.NPM,
		URL: target, Session: session, Headers: allowed, Body: payload,
	})
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return nil, err
	}
	return response(res, model)
}

var errExpired = errors.New("provider sign-in expired")

var errResponse = errors.New("invalid provider response")

func response(res *http.Response, m Model) (*http.Response, error) {
	if res == nil || res.Body == nil {
		return nil, errResponse
	}
	if res.Header.Get("X-Magpie-Sign-In") == "expired" {
		_ = res.Body.Close()
		return nil, errExpired
	}
	media := protocol.MediaType(res.Header)
	stream := media == "text/event-stream"
	if res.StatusCode < 200 || res.StatusCode >= 600 || res.StatusCode/100 == 3 || res.StatusCode < 300 && media == "" {
		_ = res.Body.Close()
		return nil, errResponse
	}
	headers := http.Header{"Content-Type": {media}}
	if retry := res.Header.Get("Retry-After"); retry != "" {
		headers.Set("Retry-After", retry)
	}
	out := *res
	out.Header, out.ContentLength = headers, -1
	if res.StatusCode >= 400 || m.Protocol == code.ProtocolGemini || m.APIID == m.ID {
		return &out, nil
	}
	if stream {
		out.Body = &events{Closer: res.Body, decoder: sse.NewRawDecoder(res.Body, wire.MaxBody), model: m}
		return &out, nil
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, wire.MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > wire.MaxBody {
		return nil, errResponse
	}
	rewritten, err := wire.RewriteResponseModel(raw, m.APIID, m.ID)
	if err != nil {
		return nil, errResponse
	}
	out.Body = io.NopCloser(bytes.NewReader(rewritten))
	return &out, nil
}

type events struct {
	io.Closer
	decoder *sse.RawDecoder
	model   Model
	pending bytes.Reader
}

func (e *events) Read(buf []byte) (int, error) {
	if e.pending.Len() > 0 {
		return e.pending.Read(buf)
	}
	frame, err := e.decoder.Next()
	if err != nil {
		return 0, err
	}
	data := bytes.TrimSpace(frame.Data)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		e.pending.Reset(frame.Bytes)
		return e.pending.Read(buf)
	}
	rewritten, err := wire.RewriteEventFrame(frame, e.model.Protocol, e.model.APIID, e.model.ID)
	if err != nil {
		return 0, errResponse
	}
	e.pending.Reset(rewritten)
	return e.pending.Read(buf)
}
