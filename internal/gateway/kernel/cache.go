package kernel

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
	"github.com/tyk-swe/olp/internal/domain/cachepolicy"
	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operationregistry"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/usage"
)

type responseCacheCall struct {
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
	metadata                 cacheMetadata
	budgetCost, budgetCharge string
	parallelEngine           *guardrails.Engine
	parallelInput            []guardrails.Segment
}

func (c *responseCacheCall) lookupResult() string {
	if c.entry == nil {
		return c.result
	}
	if c.similarity != nil {
		return "semantic-hit"
	}
	return "hit"
}

type cacheMetadata struct {
	Usage              *wire.Usage `json:"usage"`
	ProviderID         string      `json:"provider_id"`
	ProviderRevisionID string      `json:"provider_revision_id"`
	UpstreamModel      string      `json:"upstream_model"`
	UsageComplete      bool        `json:"usage_complete"`
}

func (x *Call) cacheHit() bool { return x.cache != nil && x.cache.admitted }
func (x *Call) cacheHeaders(h http.Header) {
	if x.cache == nil {
		return
	}
	h.Set("X-OLP-Cache", x.cache.result)
	if x.cacheHit() {
		h.Set("Age", strconv.FormatInt(x.cache.age, 10))
	}
}

func (x *Call) noteCacheLookupReason(reason usage.CacheLookupReason) {
	if x.family == wire.Chat && x.mode == "unary" && x.cache.policy.Mode == "exact" {
		x.cache.lookupReason = reason
	}
}

func (s *Server) initializeCache(x *Call) *fault.Error {
	if x.workflow != nil {
		return nil
	}
	// New endpoint contracts require explicit cache qualification.
	if x.prompt != nil || x.family == wire.Completions || !operationregistry.PolicyFor(x.OperationName()).CacheEligible {
		return nil
	}
	if x.Route.Cache == nil && x.request.cacheDirectives == "" {
		return nil
	}
	c, err := cachepolicy.ParseControls(x.request.cacheDirectives)
	if err != nil {
		return fault.InvalidRequest("invalid_cache_control", err.Error(), nil)
	}
	x.cache = &responseCacheCall{controls: c, result: "bypass"}
	if x.Route.Cache == nil || x.origin != "" || x.authority.Policy.ForbidResponseCache || x.authority.TaskCapability != nil || x.request.callerCredential != nil || x.providerState || x.generation.resources != nil || x.generation.continuation != nil {
		return nil
	}
	p := x.Route.Cache.Effective()
	x.cache.policy = p
	if !slices.Contains(p.Operations, x.OperationName()) || x.mode == "streaming" && p.Streaming != "replay" || len(x.attempts) == 0 {
		return nil
	}
	if c.NoStore {
		x.noteCacheLookupReason(usage.CacheLookupNoStore)
		return nil
	}
	if s.deps.Cache == nil {
		x.noteCacheLookupReason(usage.CacheLookupUnavailable)
		return nil
	}
	if x.guard.engine.HasAction(guardrailpolicy.Input, guardrailpolicy.Mask) {
		return nil
	}
	doc := x.requestDocument()
	if !doc.Valid() {
		return nil
	}
	for _, field := range []string{"previous_response_id", "conversation", "file_id", "file_ids", "batch_id"} {
		if v, ok := doc.Root().Lookup(field); ok && v.Kind() != oif.Null {
			return nil
		}
	}
	if cacheRetentionRequested(doc) || x.bypassNonSingleCacheCandidate(doc) {
		return nil
	}
	// Retained Responses defaults to store=true. Require explicit stateless
	// semantics even when the key is permitted to retain provider resources.
	if x.family == wire.Responses && x.authority.Policy.AllowProviderState {
		v, ok := doc.Root().Lookup("store")
		if !ok || v.Raw() != "false" {
			return nil
		}
	}
	if containsCacheReference(doc.Root()) {
		return nil
	}
	x.cache.result = "miss"
	return nil
}

func cacheRetentionRequested(doc oif.Document) bool {
	for _, field := range []string{"store", "background"} {
		if v, ok := doc.Root().Lookup(field); ok && v.Raw() != "false" && v.Kind() != oif.Null {
			return true
		}
	}
	return false
}

func (x *Call) bypassNonSingleCacheCandidate(doc oif.Document) bool {
	for _, field := range []string{"/n", "/candidate_count", "/candidateCount", "/generationConfig/candidateCount"} {
		if v, ok := doc.Lookup(field); ok && v.Raw() != "1" {
			if count, err := strconv.Atoi(v.Raw()); err == nil && count > 1 {
				x.noteCacheLookupReason(usage.CacheLookupMultipleChoices)
			}
			return true
		}
	}
	return false
}

func containsCacheReference(v oif.Value) bool {
	switch v.Kind() {
	case oif.Object:
		for _, m := range v.Members() {
			if (m.Name == "candidateCount" || m.Name == "candidate_count") && m.Value.Raw() != "1" {
				return true
			}
			if m.Name == "type" && slices.Contains([]string{`"image"`, `"image_url"`, `"input_image"`, `"audio"`, `"input_audio"`, `"video"`, `"document"`, `"file"`, `"input_file"`, `"item_reference"`}, m.Value.Raw()) {
				return true
			}
			if m.Name == "file_id" || m.Name == "vector_store_ids" || m.Name == "cachedContent" || m.Name == "file_uri" || m.Name == "file_data" || m.Name == "image_url" || m.Name == "input_audio" || m.Name == "inlineData" || m.Name == "fileData" || m.Name == "image" || m.Name == "audio" || m.Name == "video" || m.Name == "document" {
				return true
			}
			if containsCacheReference(m.Value) {
				return true
			}
		}
	case oif.Array:
		for _, e := range v.Elements() {
			if containsCacheReference(e) {
				return true
			}
		}
	}
	return false
}

// admitCacheAware takes only request/concurrency reservations before lookup.
// Misses then reserve the remaining dimensions; both leases settle once.
func (s *Server) admitCacheAware(ctx context.Context, x *Call, authority *keyauthority.Authority, estimate int64, ttl time.Duration, hold quota.CostReservation) *fault.Error {
	if e := s.initializeCache(x); e != nil {
		return e
	}
	if x.cache == nil || x.cache.result == "bypass" {
		var e *fault.Error
		x.lease, e = s.deps.Admission.ReserveKeyCosted(ctx, authority, x.clientSurface(), estimate, ttl, hold, x.limitRoute())
		return e
	}
	rates := cacheAuthority(*authority, true, false, false)
	var e *fault.Error
	x.cacheRateLease, e = s.deps.Admission.ReserveKeyCosted(ctx, &rates, x.clientSurface(), 0, ttl, quota.CostReservation{}, x.limitRoute())
	if e != nil {
		return e
	}
	if e = s.lookupCache(ctx, x); e != nil {
		return e
	}
	tokens, budgets := true, true
	if x.cache.entry != nil {
		tokens = slices.Contains(x.cache.policy.CountHitsAgainst, "tokens")
		budgets = slices.Contains(x.cache.policy.CountHitsAgainst, "budgets")
		estimate = 0
		if tokens {
			if actual := quota.TotalTokens(x.cache.metadata.Usage); actual != nil {
				estimate = *actual
			}
			// Final zero-token usage needs no token reservation. The limiter
			// requires a positive allowance and cannot reconcile it downward.
			tokens = estimate > 0
		}
		hold = quota.CostReservation{Amount: x.cache.budgetCost, Charge: x.cache.budgetCharge, RequestID: x.request.accountingID()}
	}
	remainder := cacheAuthority(*authority, false, tokens, budgets)
	x.lease, e = s.deps.Admission.ReserveKeyCosted(ctx, &remainder, x.clientSurface(), estimate, ttl, hold, x.limitRoute())
	if e == nil && x.cache.entry != nil {
		x.cache.admitted = true
		x.cache.result = x.cache.lookupResult()
	}
	return e
}

func cacheAuthority(a keyauthority.Authority, rates, tokens, budgets bool) keyauthority.Authority {
	filter := func(p keyauthority.AdmissionLimits) keyauthority.AdmissionLimits {
		if !rates {
			p.RequestsPerMinute = nil
			p.MaxConcurrency = nil
		}
		if !tokens {
			p.TokensPerMinute = nil
		}
		if !budgets {
			p.DailyCostLimit = nil
			p.WeeklyCostLimit = nil
			p.MonthlyCostLimit = nil
		}
		return p
	}
	if a.DelegationAgentLimits != nil {
		a.DelegationAgentLimits = &keyauthority.DelegationAgentLimits{ID: a.DelegationAgentLimits.ID, LookupID: a.DelegationAgentLimits.LookupID, Limits: filter(a.DelegationAgentLimits.Limits)}
	}
	if !rates {
		a.Policy.RequestsPerMinute = nil
		a.Policy.MaxConcurrency = nil
		a.BudgetGroupRPM = nil
		a.BudgetGroupConcurrency = nil
	}
	if !tokens {
		a.Policy.TokensPerMinute = nil
		a.BudgetGroupTPM = nil
	}
	if !budgets {
		a.Policy.DailyCostLimit = nil
		a.Policy.WeeklyCostLimit = nil
		a.Policy.MonthlyCostLimit = nil
		a.BudgetGroupDailyCostLimit = nil
		a.BudgetGroupWeeklyCostLimit = nil
		a.BudgetGroupMonthlyCostLimit = nil
		a.InstallationBudget = nil
		a.OrganizationBudget = nil
		a.ProjectBudget = nil
		a.ProjectAttributionBudgets = nil
	}
	if a.Policy.RouteLimits != nil {
		copy := keyauthority.RouteLimits{}
		for k, p := range a.Policy.RouteLimits {
			copy[k] = filter(p)
		}
		a.Policy.RouteLimits = copy
	}
	endUser := func(p *keyauthority.EndUserPolicy) *keyauthority.EndUserPolicy {
		if p == nil {
			return nil
		}
		out := *p
		out.Defaults = filter(p.Defaults)
		out.Overrides = map[string]keyauthority.AdmissionLimits{}
		for k, v := range p.Overrides {
			out.Overrides[k] = filter(v)
		}
		return &out
	}
	a.Policy.EndUserPolicy = endUser(a.Policy.EndUserPolicy)
	a.ProjectEndUserPolicy = endUser(a.ProjectEndUserPolicy)
	return a
}

func hexDigest(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

func (s *Server) recordCacheHit(x *Call) {
	c := x.cache
	a := x.attempts[0]
	currency := ""
	if a.Price != nil {
		currency = a.Price.Currency
	}
	e := &usage.CacheEvidence{Result: c.result, AgeSeconds: c.age, Similarity: c.similarity, AvoidedCost: c.budgetCost, Currency: currency}
	if slices.Contains(c.policy.CountHitsAgainst, "budgets") {
		e.BudgetCost = c.budgetCost
		e.BudgetCharge = c.budgetCharge
	}
	f := events.AttemptFact{Cache: e, Class: events.ClassCacheHit, Status: 200, StartedAt: s.Now(), ProviderID: a.ProviderID, ProviderRevisionID: a.ProviderRevisionID, TargetID: a.TargetID, UpstreamModel: a.UpstreamModel, Usage: c.metadata.Usage, UsageObserved: c.metadata.Usage != nil, UsageComplete: c.metadata.UsageComplete, Mode: x.mode}
	x.facts = append(x.facts, f)
	x.mirrors = false
}
func (s *Server) replayCache(ctx context.Context, x *Call) *Outcome {
	s.recordCacheHit(x)
	c := x.cache
	fact := &x.facts[len(x.facts)-1]
	defer func() { fact.Duration = s.Now().Sub(fact.StartedAt) }()
	if x.generation.parsed.Stream {
		for _, frame := range c.entry.Frames {
			if err := ctx.Err(); err != nil {
				return &Outcome{Err: (&AttemptFailure{class: ClassCancelled}).Fault(), Cancelled: true}
			}
			fact.Committed = true
			if err := x.generation.emit(frame); err != nil {
				return &Outcome{Err: (&AttemptFailure{class: ClassCancelled}).Fault(), Committed: true, Cancelled: true}
			}
			if x.capture != nil {
				x.capture.CaptureStreamFrame(x.family, frame)
			}
		}
		return &Outcome{Committed: true}
	}
	return &Outcome{Completion: &wire.Completion{Body: c.entry.Body, Usage: c.metadata.Usage}}
}
func (x *Call) captureCacheFrame(frame []byte) {
	c := x.cache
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
func (s *Server) storeCache(x *Call, out *Outcome, status int) {
	c := x.cache
	if c == nil || c.result != "miss" || c.controls.NoStore || out == nil || out.Err != nil || status < 200 || status >= 300 || len(x.facts) == 0 {
		return
	}
	f := x.facts[len(x.facts)-1]
	if f.Class != ClassSuccess || f.TargetID != c.target || !f.UsageComplete || f.Usage == nil && x.OperationName() != "moderation" {
		return
	}
	if out.Completion != nil {
		c.body = out.Completion.Body
	}
	if len(c.body) == 0 && len(c.frames) == 0 {
		return
	}
	metadata, _ := json.Marshal(cacheMetadata{Usage: f.Usage, ProviderID: f.ProviderID, ProviderRevisionID: f.ProviderRevisionID, UpstreamModel: f.UpstreamModel, UsageComplete: f.UsageComplete})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := s.deps.Cache.Put(ctx, c.ticket, cache.Entry{Body: c.body, Frames: c.frames, Metadata: metadata}, c.policy, c.controls, c.vector); err != nil {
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
		d, err := oif.ParseJSON(raw, doc.Limits())
		if err != nil {
			return nil, "", false
		}
		return cache.Canonical(d), scalar, true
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
	context, err := oif.ParseJSON(raw, doc.Limits())
	if err != nil {
		return nil, "", false
	}
	return cache.Canonical(context), text, true
}
