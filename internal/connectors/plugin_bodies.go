package connectors

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/plugin/abi"
	"golang.org/x/net/http/httpguts"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var memberName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

const memberNameRule = "1–128 letters, digits, underscores, hyphens and dots"

const modelValue = "model"

const hostingRewrite oif.Origin = "hosting_rewrite"

var boundMembers = map[string][]string{
	"openai-chat":        {"model", "stream", "stream_options"},
	"openai-responses":   {"model", "stream"},
	"anthropic-messages": {"model", "stream"},
}

type envelope struct {
	request  string
	fields   map[string]template
	response string
}

func parseEnvelope(declared *abi.Envelope, known func(name string) error) (*envelope, error) {
	if declared == nil {
		return nil, nil
	}
	if declared.Request == "" && declared.Response == "" {
		return nil, &ProfileError{Field: "hosting.envelope", Message: "Name the request member, the response member, or both."}
	}
	if declared.Request != "" && !memberName.MatchString(declared.Request) {
		return nil, &ProfileError{Field: "hosting.envelope.request", Message: "Name the member with " + memberNameRule + "."}
	}
	if declared.Response != "" && !memberName.MatchString(declared.Response) {
		return nil, &ProfileError{Field: "hosting.envelope.response", Message: "Name the member with " + memberNameRule + "."}
	}
	parsed := &envelope{request: declared.Request, fields: map[string]template{}, response: declared.Response}
	if len(declared.Fields) > 0 && declared.Request == "" {
		return nil, &ProfileError{Field: "hosting.envelope.fields", Message: "Declare fields only with the request member that carries the dialect's body."}
	}
	if len(declared.Fields) > 16 {
		return nil, &ProfileError{Field: "hosting.envelope.fields", Message: "Declare at most 16 fields."}
	}
	for _, name := range slices.Sorted(maps.Keys(declared.Fields)) {
		field := "hosting.envelope.fields." + name
		switch {
		case !memberName.MatchString(name):
			return nil, &ProfileError{Field: field, Message: "Name the field with " + memberNameRule + "."}
		case name == declared.Request:
			return nil, &ProfileError{Field: field, Message: "This member carries the dialect's body."}
		}
		value, err := parseValue(field, declared.Fields[name], envelopePlaceholders(known))
		if err != nil {
			return nil, err
		}
		parsed.fields[name] = value
	}
	return parsed, nil
}

func envelopePlaceholders(known func(name string) error) func(name string) error {
	return func(name string) error {
		switch {
		case name == modelValue:
			return nil
		case strings.HasPrefix(name, optionPlaceholder):
			return known(name)
		}
		return fmt.Errorf("OLP has no placeholder {%s} in an envelope field; use {model} or {options.<name>}.", name)
	}
}

func (e *envelope) wrap(body []byte, options map[string]string, model string) []byte {
	values := templateValues("", options, nil)
	values[modelValue] = model
	var wrapped bytes.Buffer
	wrapped.Grow(len(body) + 512)
	wrapped.WriteByte('{')
	for _, name := range slices.Sorted(maps.Keys(e.fields)) {
		writeMember(&wrapped, name, jsonString(e.fields[name].render(values)))
		wrapped.WriteByte(',')
	}
	writeMember(&wrapped, e.request, body)
	wrapped.WriteByte('}')
	return wrapped.Bytes()
}

func writeMember(b *bytes.Buffer, name string, value []byte) {
	b.Write(jsonString(name))
	b.WriteByte(':')
	b.Write(value)
}

func jsonString(s string) []byte {
	encoded, _ := json.Marshal(s)
	return encoded
}

func (e *envelope) unwrap(body []byte) []byte {
	document, err := oif.ParseJSON(body, oif.Limits{})
	if err != nil {
		return body
	}
	carried, found := document.Root().Lookup(e.response)
	if !found {
		return body
	}
	return carried.Bytes()
}

type envelopeStream struct {
	envelope *envelope
	events   *sse.Decoder
	pending  []byte
}

func (s *envelopeStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(s.pending) == 0 {
		event, err := s.events.NextFrame()
		if err != nil {
			return 0, err
		}
		if !event.Control {
			event.Data = string(s.envelope.unwrap([]byte(event.Data)))
		}
		s.pending = event.Encode()
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func (p *PluginProfile) requestEnvelope() *envelope {
	if p == nil || p.hosting.envelope == nil || p.hosting.envelope.request == "" {
		return nil
	}
	return p.hosting.envelope
}

func (p *PluginProfile) responseEnvelope() *envelope {
	if p == nil || p.hosting.envelope == nil || p.hosting.envelope.response == "" {
		return nil
	}
	return p.hosting.envelope
}

func (p *PluginProfile) unwrapResponse(body []byte) []byte {
	e := p.responseEnvelope()
	if e == nil {
		return body
	}
	return e.unwrap(body)
}

func (p *PluginProfile) streamPayload(reader io.Reader, maxEventBytes int) io.Reader {
	e := p.responseEnvelope()
	if e == nil {
		return reader
	}
	return &envelopeStream{envelope: e, events: sse.NewDecoder(reader, maxEventBytes)}
}

const maxRewriteDepth = 32

type rewrite struct {
	op    string
	path  []string
	value []byte
}

func parseRewrites(declared []abi.Rewrite, dialect string) ([]rewrite, error) {
	if len(declared) > 16 {
		return nil, &ProfileError{Field: "hosting.rewrites", Message: "Declare at most 16 rewrites."}
	}
	parsed := []rewrite{}
	for i, r := range declared {
		field := fmt.Sprintf("hosting.rewrites[%d]", i)
		switch r.Op {
		case abi.RewriteSet, abi.RewriteDefault:
			if _, err := oif.ParseJSON(r.Value, oif.Limits{MaxDepth: maxRewriteDepth}); len(r.Value) == 0 || err != nil {
				return nil, &ProfileError{Field: field + ".value", Message: fmt.Sprintf("Give the JSON value to %s the member to, at most %d levels deep and naming each member once.", r.Op, maxRewriteDepth)}
			}
		case abi.RewriteDelete:
			if len(r.Value) > 0 {
				return nil, &ProfileError{Field: field + ".value", Message: "Deleting a member takes no value."}
			}
		default:
			return nil, &ProfileError{Field: field + ".op", Message: "Rewrite with set, default or delete."}
		}
		names := strings.Split(strings.TrimPrefix(r.Path, "/"), "/")
		if !strings.HasPrefix(r.Path, "/") || len(names) > 8 || slices.ContainsFunc(names, func(name string) bool { return !memberName.MatchString(name) }) {
			return nil, &ProfileError{Field: field + ".path", Message: "Point at an object member with 1–8 names of " + memberNameRule + ", such as /generationConfig/seed."}
		}
		if slices.Contains(boundMembers[dialect], names[0]) {
			return nil, &ProfileError{Field: field + ".path", Message: "OLP binds /" + names[0] + " for every request of this dialect."}
		}
		for _, prior := range parsed {
			if overlaps(prior.path, names) {
				return nil, &ProfileError{Field: field + ".path", Message: "Rewrite each member once, and nothing inside a member another rewrite changes."}
			}
		}
		parsed = append(parsed, rewrite{op: r.Op, path: names, value: r.Value})
	}
	return parsed, nil
}

func overlaps(a, b []string) bool {
	n := min(len(a), len(b))
	return slices.Equal(a[:n], b[:n])
}

func (r rewrite) pointer() string { return "/" + strings.Join(r.path, "/") }

func (r rewrite) change(request oif.Document) (oif.Change, bool, error) {
	change := oif.Change{Origin: hostingRewrite, Reason: "declared " + r.op + " of the plugin profile's hosting adaptation"}
	parent := ""
	for i, name := range r.path {
		container, _ := request.Lookup(parent)
		if container.Kind() != oif.Object {
			if r.op == abi.RewriteDelete {
				return oif.Change{}, false, nil
			}
			return oif.Change{}, false, fmt.Errorf("the plugin profile's rewrite of %s needs the request's %s to be an object", r.pointer(), parent)
		}
		change.Pointer = oif.Pointer(parent, name)
		_, found := container.Lookup(name)
		switch {
		case found && i < len(r.path)-1:
			parent = change.Pointer
			continue
		case !found && r.op == abi.RewriteDelete, found && r.op == abi.RewriteDefault:
			return oif.Change{}, false, nil
		case found && r.op == abi.RewriteDelete:
			change.Remove = true
		default:
			change.Value = string(r.value)
			for _, missing := range slices.Backward(r.path[i+1:]) {
				change.Value = "{" + string(jsonString(missing)) + ":" + change.Value + "}"
			}
		}
		return change, true, nil
	}
	return oif.Change{}, false, nil
}

func (p *PluginProfile) rewrite(prepared oif.Prepared, profileID string) (oif.Prepared, error) {
	if p == nil || len(p.hosting.rewrites) == 0 {
		return prepared, nil
	}
	document := prepared.Document()
	var applied []oif.Provenance
	for _, r := range p.hosting.rewrites {
		change, changed, err := r.change(document)
		if err != nil {
			return oif.Prepared{}, err
		}
		if !changed {
			continue
		}
		if document, err = oif.Apply(document, []oif.Change{change}); err != nil {
			return oif.Prepared{}, err
		}
		applied = append(applied, oif.Provenance{Pointer: change.Pointer, Origin: change.Origin, Reason: change.Reason})
	}
	if len(applied) == 0 {
		return prepared, nil
	}
	rewritten, err := oif.PrepareDestination(prepared.Request(), prepared.Descriptor(), document, hostingRewrite, "declared rewrites of plugin profile "+profileID)
	if err != nil {
		return oif.Prepared{}, err
	}
	return rewritten.WithProvenance(prepared.Provenance()...).WithProvenance(applied...), nil
}

type GrantCredential struct {
	PluginDigest string            `json:"plugin_digest"`
	ProfileID    string            `json:"profile_id"`
	AccessToken  string            `json:"access_token"`
	Facts        map[string]string `json:"facts,omitempty"`
}

func templateValues(credential string, options, facts map[string]string) map[string]string {
	values := map[string]string{credentialValue: credential}
	for name, value := range options {
		values[optionPlaceholder+name] = value
	}
	for name, value := range facts {
		values[grantPlaceholder+name] = value
	}
	return values
}

func (p *PluginProfile) RequiresGrant() bool   { return p.declared.Grant != nil }
func (p *PluginProfile) RequiresSigning() bool { return p.declared.Signing }

func (p *PluginProfile) AcceptsGrant(grant GrantCredential) bool {
	if p.declared.Grant == nil || grant.PluginDigest == "" || grant.ProfileID == "" || grant.PluginDigest != p.profile.Plugin.Digest || grant.ProfileID != p.profile.ID {
		return false
	}
	for _, fact := range p.declared.Grant.Facts {
		if _, ok := grant.Facts[fact]; !ok {
			return false
		}
	}
	return true
}

func (p *PluginProfile) Place(req *http.Request, token string, facts, options map[string]string) ([]string, error) {
	if p.hosting.base != "" {
		if err := p.rebase(req, facts[p.hosting.base]); err != nil {
			return nil, err
		}
	}
	values := templateValues(token, options, facts)
	var sensitive []string
	if p.declared.Grant != nil {
		// Apply redacts the secret as a whole; a grant's access token is
		// only part of it.
		sensitive = append(sensitive, token)
	}
	for name, value := range p.hosting.headers {
		placed := value.render(values)
		if !httpguts.ValidHeaderFieldValue(placed) {
			return nil, ErrCredentialRejected
		}
		req.Header.Set(name, placed)
		if value.uses(credentialValue) {
			sensitive = append(sensitive, placed)
		}
	}
	if len(p.hosting.query) == 0 {
		return sensitive, nil
	}
	query := req.URL.Query()
	for name, value := range p.hosting.query {
		if _, found := query[name]; found {
			return nil, fmt.Errorf("declared query parameter %s collides with operation addressing", name)
		}
		query.Set(name, value.render(values))
		if value.uses(credentialValue) {
			sensitive = append(sensitive, url.QueryEscape(token))
		}
	}
	req.URL.RawQuery = query.Encode()
	return sensitive, nil
}

func (p *PluginProfile) PlacesGrant(facts map[string]string) error {
	if p.hosting.base == "" {
		return nil
	}
	_, err := p.baseURL(facts[p.hosting.base])
	return err
}

func (p *PluginProfile) baseURL(value string) (*url.URL, error) {
	base, err := url.Parse(value)
	if err != nil || !plainHTTPURL(base) {
		return nil, fmt.Errorf("grant fact %s holds no base URL", p.hosting.base)
	}
	origin := Origin(base)
	if !slices.Contains(p.origins, origin) {
		return nil, fmt.Errorf("grant fact %s places requests at %s, which is not one of the plugin's approved origins", p.hosting.base, origin)
	}
	base.Host = strings.TrimPrefix(origin, base.Scheme+"://")
	return base, nil
}

func plainHTTPURL(u *url.URL) bool {
	return (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func Origin(u *url.URL) string {
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	if port := u.Port(); scheme == "https" && port == "443" || scheme == "http" && port == "80" {
		host = strings.TrimSuffix(host, ":"+port)
	}
	return scheme + "://" + host
}

func (p *PluginProfile) rebase(req *http.Request, value string) error {
	base, err := p.baseURL(value)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCredentialRejected, err)
	}
	if req.URL.Scheme+"://"+req.URL.Host != grantBase {
		return errors.New("the request is not addressed from the provider's endpoint")
	}
	rebased := *req.URL
	rebased.Scheme, rebased.Host = base.Scheme, base.Host
	rebased.Path = strings.TrimSuffix(base.Path, "/") + req.URL.Path
	rebased.RawPath = strings.TrimSuffix(base.EscapedPath(), "/") + req.URL.EscapedPath()
	req.URL, req.Host = &rebased, base.Host
	return nil
}

func ConfigurableHeader(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for _, r := range name {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	h := strings.ToLower(name)
	if strings.HasPrefix(h, "x-olp-") {
		return false
	}
	switch h {
	case "host", "keep-alive", "proxy-authenticate", "content-length", "transfer-encoding", "connection", "cookie", "proxy-authorization", "proxy-connection", "upgrade", "te", "trailer", "content-type", "content-encoding", "accept", "traceparent", "tracestate", "x-request-id":
		return false
	}
	return true
}
