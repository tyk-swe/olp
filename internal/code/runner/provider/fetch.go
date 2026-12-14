package provider

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/host"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
)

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
	}
	base, ok := chatBase(m.NPM)
	if !ok {
		return "", "", ""
	}
	copilot := m.NPM == "@ai-sdk/github-copilot" || strings.HasPrefix(providerID, "github-copilot")
	if copilot && copilotResponses(m.APIID) {
		return code.ProtocolResponses, "/responses", base
	}
	return code.ProtocolChat, "/chat/completions", base
}

func chatBase(npm string) (string, bool) {
	switch npm {
	case "@ai-sdk/openai-compatible":
		return "", true
	case "@ai-sdk/github-copilot":
		return "https://api.githubcopilot.com", true
	case "@ai-sdk/xai":
		return "https://api.x.ai/v1", true
	case "@ai-sdk/mistral":
		return "https://api.mistral.ai/v1", true
	case "@ai-sdk/groq":
		return "https://api.groq.com/openai/v1", true
	case "@ai-sdk/deepseek":
		return "https://api.deepseek.com/v1", true
	default:
		return "", false
	}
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

func requestHeaders(headers http.Header, protocol code.Protocol) map[string]string {
	out := map[string]string{"content-type": "application/json"}
	for _, name := range []string{"Accept", "Anthropic-Version", "Anthropic-Beta", "OpenAI-Beta"} {
		if v := headers.Get(name); v != "" && !strings.ContainsAny(v, "\r\n") {
			out[strings.ToLower(name)] = v
		}
	}
	if protocol == code.ProtocolMessages && out["anthropic-version"] == "" {
		out["anthropic-version"] = "2023-06-01"
	}
	return out
}

func requestBody(p Provider, m Model, body []byte) ([]byte, error) {
	if !p.SignedIn || m.pin != pinFor(p, m) || !slices.ContainsFunc(p.Models, func(candidate Model) bool { return candidate.pin == m.pin }) {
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

func Fetch(ctx context.Context, rpc RPC, p Provider, model Model, session string, headers http.Header, body []byte) (*http.Response, error) {
	payload, err := requestBody(p, model, body)
	if err != nil {
		return nil, err
	}
	l, err := accountCall[loader](ctx, rpc, "load", account{Provider: p.ID, Account: p.ID})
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
	res, err := rpc.Fetch(ctx, host.FetchRequest{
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

var ErrExpired = errors.New("provider sign-in expired")

var errReply = errors.New("invalid provider response")

func response(res *http.Response, m Model) (*http.Response, error) {
	if res == nil || res.Body == nil {
		return nil, errReply
	}
	if res.Header.Get("X-Magpie-Sign-In") == "expired" {
		_ = res.Body.Close()
		return nil, ErrExpired
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	stream := media == "text/event-stream"
	jsonBody := media == "application/json" || (strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json"))
	if res.StatusCode < 200 || res.StatusCode >= 600 || res.StatusCode/100 == 3 || (!stream && !jsonBody) {
		_ = res.Body.Close()
		return nil, errReply
	}
	headers := http.Header{"Content-Type": {media}}
	if retry := res.Header.Get("Retry-After"); retry != "" {
		headers.Set("Retry-After", retry)
	}
	out := *res
	out.Header, out.ContentLength = headers, -1
	if m.Protocol == code.ProtocolGemini || m.APIID == m.ID {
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
		return nil, errReply
	}
	rewritten, err := wire.RewriteResponseModel(raw, m.APIID, m.ID)
	if err != nil {
		return nil, errReply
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
		return 0, errReply
	}
	e.pending.Reset(rewritten)
	return e.pending.Read(buf)
}
