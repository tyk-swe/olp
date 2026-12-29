package respcache

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/cache"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/oif/canonical"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

const readTimeout = 100 * time.Millisecond

type subject struct {
	attempt  routing.Attempt
	provider routing.Provider
	document oif.Document
}

type address struct {
	space   cache.Space
	encoded []byte
	query   string
}

type searchResult struct {
	ticket     cache.Ticket
	entry      *cache.Entry
	vector     []float32
	similarity *float64
	bypass     bool
	reason     usage.CacheLookupReason
}

func (s *Service) lookup(ctx context.Context, c *State, x *Request) *fault.Error {
	attempt := x.Attempts[0]
	provider, _ := x.Snapshot.FindProvider(attempt.ProviderID)
	document, refusal := x.Prepare(&provider, attempt)
	if refusal != nil {
		return refusal
	}
	candidate := subject{attempt: attempt, provider: provider, document: document}
	if retentionRequested(candidate.document) || c.bypassCandidateCount(x, candidate.document) {
		c.result = "bypass"
		return nil
	}
	c.target = candidate.attempt.TargetID
	addr, ok := s.address(c, x, candidate)
	if !ok {
		c.result = "bypass"
		return nil
	}
	if err := x.CheckParallel(ctx); err != nil {
		return fault.Guardrail(err)
	}
	span := telemetry.CacheLookup.Start(ctx)
	defer func() { span.EndLookup(c.lookupResult(), string(c.lookupReason)) }()
	found := s.search(ctx, c, x, addr)
	c.ticket, c.vector, c.similarity = found.ticket, found.vector, found.similarity
	if found.reason != "" {
		c.noteLookupReason(x, found.reason)
	}
	if found.bypass {
		c.result, c.backendIssue = "bypass", true
		return nil
	}
	if found.entry == nil {
		return nil
	}
	metadata, replayable := candidate.replays(found.entry, x.Operation)
	c.metadata = metadata
	if !replayable {
		c.result = "bypass"
		return nil
	}
	c.entry = found.entry
	c.age = int64(max(x.Now().Sub(found.entry.CreatedAt)/time.Second, 0))
	c.budgetCost, c.budgetCharge = s.hitSpend(x, candidate, metadata)
	return nil
}

type snapshotFingerprints struct {
	snapshot   *routing.View
	routes     sync.Map
	guardrails sync.Map
	embeddings sync.Map
}

func (s *Service) fingerprintsFor(snapshot *routing.View) *snapshotFingerprints {
	if c := s.fingerprints.Load(); c != nil && c.snapshot == snapshot {
		return c
	}
	c := &snapshotFingerprints{snapshot: snapshot}
	s.fingerprints.Store(c)
	return c
}

func (c *snapshotFingerprints) routeJSON(route *routing.Route) json.RawMessage {
	if raw, ok := c.routes.Load(route.Slug); ok {
		if cached, valid := raw.(json.RawMessage); valid {
			return cached
		}
	}
	data, _ := json.Marshal(route)
	raw := json.RawMessage(data)
	c.routes.Store(route.Slug, raw)
	return raw
}

func (c *snapshotFingerprints) guardrailJSON(boundary guardrails.Boundary) (json.RawMessage, error) {
	if raw, ok := c.guardrails.Load(boundary); ok {
		if cached, valid := raw.(json.RawMessage); valid {
			return cached, nil
		}
	}
	entries, err := c.snapshot.GuardrailEntries(boundary)
	if err != nil {
		return nil, err
	}
	data, _ := json.Marshal(entries)
	raw := json.RawMessage(data)
	c.guardrails.Store(boundary, raw)
	return raw, nil
}

func (c *snapshotFingerprints) embeddingBytes(slug string) ([]byte, bool) {
	if raw, ok := c.embeddings.Load(slug); ok {
		if cached, valid := raw.([]byte); valid {
			return cached, true
		}
	}
	embedding, ok := c.snapshot.FindRoute(slug)
	if !ok {
		return nil, false
	}
	revision, _ := json.Marshal(embedding)
	for _, target := range embedding.Targets {
		provider, _ := c.snapshot.LookupProvider(target.ProviderID)
		revision = append(revision, []byte(provider.RevisionID())...)
	}
	c.embeddings.Store(slug, revision)
	return revision, true
}

func (s *Service) address(c *State, x *Request, candidate subject) (address, bool) {
	project := x.Project
	fingerprint, ok := s.fingerprint(c, x, candidate, project)
	if !ok {
		return address{}, false
	}
	space := cache.Space{Project: project, Route: x.Route.ID, NamedRoute: x.Named.ID, Scope: c.scope(x, project), Namespace: c.controls.Namespace, Fingerprint: hexDigest(fingerprint)}
	if c.policy.Mode != "semantic" {
		return address{space: space, encoded: canonical.Encode(candidate.document.Root())}, true
	}
	settings, query, ok := semanticInput(candidate.document, c.policy.AllowMultiturn)
	if !ok {
		return address{}, false
	}
	// Match every non-query setting exactly, including prior conversation.
	space.Fingerprint = space.Fingerprint + ":" + hexDigest(settings)
	return address{space: space, encoded: append(settings, []byte(query)...), query: query}, true
}

func (c *State) scope(x *Request, project string) string {
	switch c.policy.Scope {
	case "project":
		return project
	case "route":
		return x.Route.ID
	}
	return x.KeyID
}

var fingerprintHeaderNames = [...]string{
	"Anthropic-Beta",
	"Anthropic-Version",
	"OpenAI-Beta",
	"OpenAI-Organization",
	"OpenAI-Project",
	"X-OLP-Client-Contract",
}

func appendJSONString(dst []byte, s string) []byte {
	for i := range len(s) {
		b := s[i]
		if b < 0x20 || b >= 0x80 || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
			encoded, _ := json.Marshal(s)
			return append(dst, encoded...)
		}
	}
	dst = append(dst, '"')
	dst = append(dst, s...)
	return append(dst, '"')
}

func appendProviderHeadersJSON(dst []byte, h http.Header) []byte {
	if len(h) == 0 {
		return append(dst, '{', '}')
	}
	dst = append(dst, '{')
	first := true
	for _, name := range fingerprintHeaderNames {
		vals := h.Values(name)
		if len(vals) == 0 {
			continue
		}
		if !first {
			dst = append(dst, ',')
		}
		first = false
		dst = appendJSONString(dst, name)
		dst = append(dst, ':', '[')
		for i, v := range vals {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendJSONString(dst, v)
		}
		dst = append(dst, ']')
	}
	return append(dst, '}')
}

func (s *Service) fingerprint(c *State, x *Request, candidate subject, project string) ([]byte, bool) {
	fc := s.fingerprintsFor(x.Snapshot)
	entries, err := fc.guardrailJSON(guardrails.Boundary{ProjectID: cmp.Or(project, guardrails.InstallationProject), RouteID: x.Route.ID, KeyID: x.KeyID})
	if err != nil {
		return nil, false
	}
	dialect := x.Dialect
	includeUsage := x.Mode == "streaming" && x.Family == wire.Chat && x.Parsed.IncludeUsage
	reasoningVisibility := protocols.ReasoningVisibility(x.Family, x.Parsed)
	routeRaw := fc.routeJSON(x.Route)
	var embeddingSuffix []byte
	if c.policy.Mode == "semantic" {
		var ok bool
		embeddingSuffix, ok = fc.embeddingBytes(c.policy.EmbeddingRoute)
		if !ok {
			return nil, false
		}
	}
	buf := make([]byte, 0, len(routeRaw)+len(entries)+len(embeddingSuffix)+256)
	buf = append(buf, '[')
	buf = appendJSONString(buf, x.Route.RevisionID)
	buf = append(buf, ',')
	if len(routeRaw) > 0 {
		buf = append(buf, routeRaw...)
	} else {
		buf = append(buf, "null"...)
	}
	buf = append(buf, ',')
	if len(entries) > 0 {
		buf = append(buf, entries...)
	} else {
		buf = append(buf, "null"...)
	}
	buf = append(buf, ',')
	buf = appendJSONString(buf, candidate.provider.RevisionID)
	buf = append(buf, ',')
	buf = appendJSONString(buf, candidate.attempt.TargetID)
	buf = append(buf, ',')
	buf = appendJSONString(buf, x.Surface)
	buf = append(buf, ',')
	buf = appendJSONString(buf, string(x.Family))
	buf = append(buf, ',')
	buf = append(buf, `{"ID":`...)
	buf = appendJSONString(buf, dialect.ID)
	buf = append(buf, `,"Revision":`...)
	buf = appendJSONString(buf, dialect.Revision)
	buf = append(buf, '}', ',')
	buf = appendJSONString(buf, x.Named.ID)
	buf = append(buf, ',')
	buf = appendJSONString(buf, x.Named.RevisionID)
	buf = append(buf, ',')
	// Multiple concrete names on one wildcard route may use the same
	// upstream model. The cached response carries the caller's model name.
	buf = appendJSONString(buf, cmp.Or(x.RequestedModel, x.Named.Slug))
	buf = append(buf, ',')
	buf = appendJSONString(buf, x.Mode)
	buf = append(buf, ',')
	buf = appendProviderHeadersJSON(buf, x.Headers)
	buf = append(buf, ',')
	if x.Query == nil {
		buf = append(buf, "null"...)
	} else if len(x.Query) == 0 {
		buf = append(buf, '{', '}')
	} else {
		q, _ := json.Marshal(x.Query)
		buf = append(buf, q...)
	}
	buf = append(buf, ',')
	buf = appendJSONString(buf, x.embeddingEncoding())
	buf = append(buf, ',')
	if includeUsage {
		buf = append(buf, "true"...)
	} else {
		buf = append(buf, "false"...)
	}
	buf = append(buf, ',')
	if reasoningVisibility {
		buf = append(buf, "true"...)
	} else {
		buf = append(buf, "false"...)
	}
	buf = append(buf, ',')
	buf = appendJSONString(buf, protocols.ReplayPrefix)
	buf = append(buf, ']')
	if len(embeddingSuffix) > 0 {
		buf = append(buf, embeddingSuffix...)
	}
	return buf, true
}

func (x *Request) embeddingEncoding() string {
	if x.Unary || x.Family != wire.Embeddings {
		return ""
	}
	return cmp.Or(protocols.EmbeddingEncoding(x.Parsed, nil), "float")
}

func (s *Service) search(ctx context.Context, c *State, x *Request, addr address) searchResult {
	exact, err := s.exact(ctx, c, addr)
	if err != nil {
		return searchResult{bypass: true, reason: usage.CacheLookupUnavailable}
	}
	if c.policy.Mode != "semantic" || exact.entry != nil {
		return exact
	}
	vector, vectorSpace, err := s.embedding(ctx, x, c.policy.EmbeddingRoute, addr.query)
	ticket := exact.ticket
	ticket.VectorSpace = vectorSpace
	if err != nil {
		return searchResult{ticket: ticket, vector: vector, bypass: true}
	}
	if c.controls.NoCache {
		return searchResult{ticket: ticket, vector: vector}
	}
	lookup, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	entry, similarity, err := s.backend.Nearest(lookup, ticket, vector, c.policy, c.controls)
	if err != nil {
		return searchResult{ticket: ticket, vector: vector, bypass: true}
	}
	if entry == nil {
		return searchResult{ticket: ticket, vector: vector}
	}
	return searchResult{ticket: ticket, vector: vector, entry: entry, similarity: &similarity}
}

func (s *Service) exact(ctx context.Context, c *State, addr address) (searchResult, error) {
	lookup, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	if c.controls.NoCache {
		ticket, err := s.backend.Begin(lookup, addr.space, addr.encoded)
		if err != nil {
			return searchResult{}, err
		}
		return searchResult{ticket: ticket, reason: usage.CacheLookupRefresh}, nil
	}
	ticket, entry, err := s.backend.Lookup(lookup, addr.space, addr.encoded, c.controls)
	return searchResult{ticket: ticket, entry: entry}, err
}

func (candidate subject) replays(entry *cache.Entry, operation string) (entryMetadata, bool) {
	var metadata entryMetadata
	if json.Unmarshal(entry.Metadata, &metadata) != nil {
		return metadata, false
	}
	produced := metadata.ProviderID == candidate.attempt.ProviderID && metadata.ProviderRevisionID == candidate.provider.RevisionID && metadata.UpstreamModel == candidate.attempt.UpstreamModel
	metered := metadata.UsageComplete && (metadata.Usage != nil || operation == "moderation")
	return metadata, produced && metered
}

func (s *Service) hitSpend(x *Request, candidate subject, metadata entryMetadata) (string, string) {
	attempt, provider := candidate.attempt, candidate.provider
	fact := events.AttemptFact{Class: events.ClassSuccess, Status: 200, Usage: metadata.Usage, UsageObserved: metadata.Usage != nil, UsageComplete: metadata.UsageComplete}
	used := events.AttemptUsage(&fact, x.Operation)
	at := x.Now()
	cost, priced := hitCost(x, attempt, used, at)
	spend := "0"
	var costed *rates.Cost
	if priced {
		spend, costed = cost.String(), &cost
	}
	revision := x.RateCard(attempt.ProviderID, at)
	if revision == nil {
		return spend, spend
	}
	charge, ok := revision.Charge(used, at, true, costed, string(provider.Kind), provider.VendorID, attempt.UpstreamModel, x.Operation)
	if !ok {
		return spend, spend
	}
	return spend, charge.String()
}

func hitCost(x *Request, attempt routing.Attempt, used usage.AttemptUsage, at time.Time) (rates.Cost, bool) {
	if attempt.Price == nil {
		return rates.Cost{}, false
	}
	cost, ok := attempt.Price.Cost(used, at, true, attempt.Discount)
	if !ok {
		return rates.Cost{}, false
	}
	if x.Committed(attempt.ProviderID, at) {
		return rates.Cost{}, true
	}
	return cost, true
}
