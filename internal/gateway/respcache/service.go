package respcache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/cache"
	cachepolicy "github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/oif/canonical"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type State struct {
	rateLease                *admission.Lease
	policy                   cachepolicy.Policy
	controls                 cachepolicy.Controls
	ticket                   cache.Ticket
	entry                    *cache.Entry
	admitted                 bool // Set only after the replay passes admission.
	embeddingDispatched      bool // An embedding consumed the parent's shared request reservation.
	result                   string
	lookupReason             usage.CacheLookupReason
	backendIssue             bool
	age                      int64
	similarity               *float64
	vector                   []float32
	body                     []byte
	frames                   [][]byte
	size                     int
	storedBytes              int
	target                   string
	metadata                 entryMetadata
	budgetCost, budgetCharge string
}

func (c *State) lookupResult() string {
	if c.entry == nil {
		return c.result
	}
	if c.similarity != nil {
		return "semantic-hit"
	}
	return "hit"
}

type entryMetadata struct {
	Usage              *wire.Usage `json:"usage"`
	ProviderID         string      `json:"provider_id"`
	ProviderRevisionID string      `json:"provider_revision_id"`
	UpstreamModel      string      `json:"upstream_model"`
	UsageComplete      bool        `json:"usage_complete"`
}

func (c *State) Hit() bool { return c != nil && c.admitted }
func (c *State) Headers(h http.Header) {
	if c == nil {
		return
	}
	h.Set("X-OLP-Cache", c.result)
	if c.Hit() {
		h.Set("Age", strconv.FormatInt(c.age, 10))
	}
}

func (c *State) noteLookupReason(x *Request, reason usage.CacheLookupReason) {
	if x.Family == wire.Chat && x.Mode == "unary" && c.policy.Mode == "exact" {
		c.lookupReason = reason
	}
}

func (s *Service) Initialize(x *Request) (*State, *fault.Error) {
	if x.Skip {
		return nil, nil
	}
	// New endpoint contracts require explicit cache qualification.
	if x.Family == wire.Completions || !registry.PolicyFor(x.Operation).CacheEligible {
		return nil, nil
	}
	if x.Route.Cache == nil && x.Directives == "" {
		return nil, nil
	}
	controls, err := cachepolicy.ParseControls(x.Directives)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_cache_control", err.Error(), nil)
	}
	c := &State{controls: controls, result: "bypass"}
	if x.Route.Cache == nil || x.Origin != "" || x.Authority.Policy.ForbidResponseCache || x.Authority.TaskCapability != nil || x.Stateful {
		return c, nil
	}
	p := x.Route.Cache.Effective()
	c.policy = p
	if !slices.Contains(p.Operations, x.Operation) || x.Mode == "streaming" && p.Streaming != "replay" || len(x.Attempts) == 0 {
		return c, nil
	}
	if controls.NoStore {
		c.noteLookupReason(x, usage.CacheLookupNoStore)
		return c, nil
	}
	if s == nil || s.backend == nil {
		c.noteLookupReason(x, usage.CacheLookupUnavailable)
		return c, nil
	}
	if x.Guards.HasAction(guardrail.Input, guardrail.Mask) {
		return c, nil
	}
	doc := x.Document
	if !doc.Valid() {
		return c, nil
	}
	for _, field := range []string{"previous_response_id", "conversation", "file_id", "file_ids", "batch_id"} {
		if v, ok := doc.Root().Lookup(field); ok && v.Kind() != oif.Null {
			return c, nil
		}
	}
	if protocols.HasReasoningHistory(doc, x.Family) || retentionRequested(doc) || c.bypassCandidateCount(x, doc) {
		return c, nil
	}
	// Retained Responses defaults to store=true. Require explicit stateless
	// semantics even when the key is permitted to retain provider resources.
	if x.Family == wire.Responses && x.Authority.Policy.AllowProviderState {
		v, ok := doc.Root().Lookup("store")
		if !ok || v.Raw() != "false" {
			return c, nil
		}
	}
	if containsReference(doc.Root()) {
		return c, nil
	}
	c.result = "miss"
	return c, nil
}

func retentionRequested(doc oif.Document) bool {
	for _, field := range []string{"store", "background"} {
		if v, ok := doc.Root().Lookup(field); ok && v.Raw() != "false" && v.Kind() != oif.Null {
			return true
		}
	}
	return false
}

func (c *State) bypassCandidateCount(x *Request, doc oif.Document) bool {
	root := doc.Root()
	for _, field := range [...]string{"n", "candidate_count", "candidateCount"} {
		v, present := root.Lookup(field)
		if !present {
			continue
		}
		count, valid := wire.Count(v)
		if valid && count == 1 {
			continue
		}
		if valid && count > 1 {
			c.noteLookupReason(x, usage.CacheLookupMultipleChoices)
		}
		return true
	}
	if genCfg, ok := root.Lookup("generationConfig"); ok {
		if v, present := genCfg.Lookup("candidateCount"); present {
			count, valid := wire.Count(v)
			if valid && count == 1 {
				return false
			}
			if valid && count > 1 {
				c.noteLookupReason(x, usage.CacheLookupMultipleChoices)
			}
			return true
		}
	}
	return false
}

func containsReference(v oif.Value) bool {
	switch v.Kind() {
	case oif.Object:
		for i := range v.Len() {
			m := v.MemberAt(i)
			switch m.Name {
			case "candidateCount", "candidate_count":
				if !wire.IsOne(m.Value.Raw()) {
					return true
				}
			case "type":
				switch m.Value.Raw() {
				case `"image"`, `"image_url"`, `"input_image"`, `"audio"`, `"input_audio"`, `"video"`, `"document"`, `"file"`, `"input_file"`, `"item_reference"`:
					return true
				}
			case "file_id", "vector_store_ids", "cachedContent", "file_uri", "file_data", "image_url", "input_audio", "inlineData", "fileData", "image", "audio", "video", "document":
				return true
			}
			if containsReference(m.Value) {
				return true
			}
		}
	case oif.Array:
		for i := range v.Len() {
			if containsReference(v.Elem(i)) {
				return true
			}
		}
	}
	return false
}

// admitCacheAware takes only request/concurrency reservations before lookup.
// Misses then reserve the remaining dimensions; both leases settle once.
func (s *Service) Admit(ctx context.Context, c *State, x *Request, applicable keyauthority.ApplicableLimits, req quota.KeyRequest, admit *quota.Admission) (*admission.Lease, *fault.Error) {
	if c == nil || c.result == "bypass" {
		return admit.ReserveKey(ctx, applicable, req)
	}
	rateRequest := quota.KeyRequest{Exclude: req.Exclude | keyauthority.Tokens | keyauthority.Budgets, Surface: req.Surface, TTL: req.TTL}
	lease, e := admit.ReserveKey(ctx, applicable, rateRequest)
	c.rateLease = lease
	if e != nil {
		return nil, e
	}
	if e := s.lookup(ctx, c, x); e != nil {
		return nil, e
	}
	remaining, e := admit.ReserveKey(ctx, applicable, c.remainingReservation(req, x.AccountingID))
	if e == nil && c.entry != nil {
		c.admitted = true
		c.result = c.lookupResult()
	}
	return remaining, e
}

func (c *State) remainingReservation(req quota.KeyRequest, accountingID string) quota.KeyRequest {
	excluded := req.Exclude | keyauthority.Requests | keyauthority.Concurrency
	if c.entry == nil {
		return quota.KeyRequest{Surface: req.Surface, TTL: req.TTL, Tokens: req.Tokens, Cost: req.Cost, Exclude: excluded}
	}
	tokens := c.hitTokens()
	if tokens <= 0 {
		excluded |= keyauthority.Tokens
	}
	if !slices.Contains(c.policy.CountHitsAgainst, "budgets") {
		excluded |= keyauthority.Budgets
	}
	return quota.KeyRequest{
		Surface: req.Surface, TTL: req.TTL, Tokens: tokens, Exclude: excluded,
		Cost: quota.CostReservation{Amount: c.budgetCost, Charge: c.budgetCharge, RequestID: accountingID},
	}
}

func (c *State) hitTokens() int64 {
	if !c.CountsTokens() {
		return 0
	}
	if actual := quota.TotalTokens(c.metadata.Usage); actual != nil {
		return *actual
	}
	return 0
}

func hexDigest(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

func (c *State) Discard() {
	if c != nil && c.result == "miss" {
		c.result = "bypass"
		c.frames = nil
		c.body = nil
	}
}

func (c *State) CaptureFrame(frame []byte) {
	if c == nil || c.result != "miss" || c.controls.NoStore {
		return
	}
	c.size += len(frame)
	if c.size+32*(len(c.frames)+1) > c.policy.MaxEntryBytes {
		c.result = "bypass"
		c.frames = nil
		return
	}
	c.frames = append(c.frames, slices.Clone(frame))
}
func (s *Service) Store(c *State, operation string, facts []events.AttemptFact, completion *wire.Completion, failure *fault.Error, status int) {
	if c == nil || c.result != "miss" || c.controls.NoStore || failure != nil || status < 200 || status >= 300 || len(facts) == 0 {
		return
	}
	f := facts[len(facts)-1]
	if f.Class != events.ClassSuccess || f.TargetID != c.target || !f.UsageComplete || f.Usage == nil && operation != "moderation" {
		return
	}
	if completion != nil {
		c.body = completion.Body
	}
	if len(c.body) == 0 && len(c.frames) == 0 {
		return
	}
	metadata, _ := json.Marshal(entryMetadata{Usage: f.Usage, ProviderID: f.ProviderID, ProviderRevisionID: f.ProviderRevisionID, UpstreamModel: f.UpstreamModel, UsageComplete: f.UsageComplete})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := s.backend.Put(ctx, c.ticket, cache.Entry{Body: c.body, Frames: c.frames, Metadata: metadata}, c.policy, c.controls, c.vector); err != nil {
		if !errors.Is(err, cache.ErrNotStored) {
			c.backendIssue = true
		}
	} else {
		c.storedBytes = len(c.body) + c.size
	}
}

// Semantic matching varies only the final user text; everything else, including
// a multi-turn prefix, tools, and output controls, remains in the exact bucket.
func semanticInput(doc oif.Document, multiturn bool) ([]byte, string, bool) {
	var root map[string]json.RawMessage
	if json.Unmarshal(doc.Bytes(), &root) != nil {
		return nil, "", false
	}
	if !multiturn {
		if _, ok := root["tools"]; ok {
			return nil, "", false
		}
		if _, ok := root["functions"]; ok {
			return nil, "", false
		}
	}
	field := "messages"
	if _, ok := root[field]; !ok {
		field = "input"
		if _, ok := root[field]; !ok {
			field = "contents"
		}
	}
	var scalar string
	if field == "input" && json.Unmarshal(root[field], &scalar) == nil && scalar != "" {
		root[field] = json.RawMessage(`""`)
		raw, _ := json.Marshal(root)
		d, err := ingress.ParseJSON(raw, doc.Limits())
		if err != nil {
			return nil, "", false
		}
		return canonical.Encode(d.Root()), scalar, true
	}

	var messages []map[string]json.RawMessage
	if json.Unmarshal(root[field], &messages) != nil || len(messages) == 0 {
		return nil, "", false
	}
	if !multiturn {
		for _, message := range messages[:len(messages)-1] {
			if role := string(message["role"]); role != `"system"` && role != `"developer"` {
				return nil, "", false
			}
		}
	}
	last := messages[len(messages)-1]
	if string(last["role"]) != `"user"` {
		return nil, "", false
	}
	var text string
	contentField := "content"
	if field == "contents" {
		contentField = "parts"
	}
	if json.Unmarshal(last[contentField], &text) != nil {
		var blocks []map[string]json.RawMessage
		if json.Unmarshal(last[contentField], &blocks) != nil || len(blocks) != 1 {
			return nil, "", false
		}
		kind := string(blocks[0]["type"])
		if kind != "" && kind != `"text"` && kind != `"input_text"` || json.Unmarshal(blocks[0]["text"], &text) != nil {
			return nil, "", false
		}
		blocks[0]["text"] = json.RawMessage(`""`)
		last[contentField], _ = json.Marshal(blocks)
	} else {
		last[contentField] = json.RawMessage(`""`)
	}
	if text == "" {
		return nil, "", false
	}
	root[field], _ = json.Marshal(messages)
	raw, _ := json.Marshal(root)
	context, err := ingress.ParseJSON(raw, doc.Limits())
	if err != nil {
		return nil, "", false
	}
	return canonical.Encode(context.Root()), text, true
}

func PromptKey(route *routing.Route, project, key string, attribution map[string]string) string {
	if route == nil || route.PromptCache == nil {
		return ""
	}
	session := ""
	if route.PromptCache.KeySource == "session" {
		session = attribution[route.PromptCache.SessionLabel]
		if session == "" {
			return ""
		}
	}
	raw, _ := json.Marshal([]string{"olp-provider-prompt-cache-v1", project, key, session})
	return hexDigest(raw)
}
