package respcache

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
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

const cacheReadTimeout = 100 * time.Millisecond

type cacheSubject struct {
	attempt  routing.Attempt
	provider routing.Provider
	document oif.Document
}

type cacheAddress struct {
	space   cache.Space
	encoded []byte
	query   string
}

type cacheSearch struct {
	ticket     cache.Ticket
	entry      *cache.Entry
	vector     []float32
	similarity *float64
	bypass     bool
	reason     usage.CacheLookupReason
}

func (s *Service) Lookup(ctx context.Context, c *State, x Request) *fault.Error {
	attempt := x.Attempts[0]
	provider, _ := x.Snapshot.FindProvider(attempt.ProviderID)
	document, refusal := x.Prepare(&provider, attempt)
	if refusal != nil {
		return refusal
	}
	subject := cacheSubject{attempt: attempt, provider: provider, document: document}
	if cacheRetentionRequested(subject.document) || c.bypassNonSingleCacheCandidate(x, subject.document) {
		c.result = "bypass"
		return nil
	}
	c.target = subject.attempt.TargetID
	address, ok := s.cacheAddress(c, x, subject)
	if !ok {
		c.result = "bypass"
		return nil
	}
	inspected, err := x.CheckParallel(ctx)
	if err != nil {
		return fault.Guardrail(err)
	}
	if inspected != nil {
		c.parallelEngine = inspected.Engine
		c.parallelInput = slices.Clone(inspected.Input)
	}
	span := telemetry.CacheLookup.Start(ctx)
	defer func() { span.EndLookup(c.lookupResult(), string(c.lookupReason)) }()
	found := s.searchCache(ctx, c, x, address)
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
	metadata, replayable := subject.replays(found.entry, x.Operation)
	c.metadata = metadata
	if !replayable {
		c.result = "bypass"
		return nil
	}
	c.entry = found.entry
	c.age = int64(max(x.Now().Sub(found.entry.CreatedAt)/time.Second, 0))
	c.budgetCost, c.budgetCharge = s.cacheHitSpend(x, subject, metadata)
	return nil
}

type snapshotFingerprintCache struct {
	snapshot   *routing.View
	routes     sync.Map
	guardrails sync.Map
	embeddings sync.Map
}

func (s *Service) fingerprintCache(snapshot *routing.View) *snapshotFingerprintCache {
	if c := s.fingerprints.Load(); c != nil && c.snapshot == snapshot {
		return c
	}
	c := &snapshotFingerprintCache{snapshot: snapshot}
	s.fingerprints.Store(c)
	return c
}

func (c *snapshotFingerprintCache) routeJSON(route *routing.Route) json.RawMessage {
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

func (c *snapshotFingerprintCache) guardrailJSON(boundary guardrails.Boundary) (json.RawMessage, error) {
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

func (c *snapshotFingerprintCache) embeddingBytes(slug string) ([]byte, bool) {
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

func (s *Service) cacheAddress(c *State, x Request, subject cacheSubject) (cacheAddress, bool) {
	project := x.Project
	fingerprint, ok := s.cacheFingerprint(c, x, subject, project)
	if !ok {
		return cacheAddress{}, false
	}
	sum := sha256.Sum256(fingerprint)
	space := cache.Space{Project: project, Route: x.Route.ID, NamedRoute: x.Named.ID, Scope: c.scope(x, project), Fingerprint: hex.EncodeToString(sum[:])}
	if c.policy.Mode != "semantic" {
		return cacheAddress{space: space, encoded: canonical.Encode(subject.document.Root())}, true
	}
	settings, query, ok := semanticInput(subject.document, c.policy.AllowMultiturn)
	if !ok {
		return cacheAddress{}, false
	}
	// Match every non-query setting exactly, including prior conversation.
	space.Fingerprint = space.Fingerprint + ":" + hexDigest(settings)
	return cacheAddress{space: space, encoded: append(settings, []byte(query)...), query: query}, true
}

func (c *State) scope(x Request, project string) string {
	switch c.policy.Scope {
	case "project":
		return project
	case "route":
		return x.Route.ID
	}
	return x.KeyID
}

func (s *Service) cacheFingerprint(c *State, x Request, subject cacheSubject, project string) ([]byte, bool) {
	fc := s.fingerprintCache(x.Snapshot)
	entries, err := fc.guardrailJSON(guardrails.Boundary{ProjectID: cmp.Or(project, guardrails.InstallationProject), RouteID: x.Route.ID, KeyID: x.KeyID})
	if err != nil {
		return nil, false
	}
	dialect := x.Dialect
	includeUsage := x.Mode == "streaming" && x.Family == wire.Chat && x.Parsed.IncludeUsage
	reasoningVisibility := protocols.ReasoningVisibility(x.Family, x.Parsed)
	routeRaw := fc.routeJSON(x.Route)
	fingerprint, _ := json.Marshal([]any{x.Route.RevisionID, routeRaw, entries, subject.provider.RevisionID, subject.attempt.TargetID, x.Surface, x.Family, dialect, x.Named.ID, x.Named.RevisionID, x.Named.Slug, x.Mode, x.cachedProviderHeaders(), x.Query, x.cachedEncoding(), includeUsage, reasoningVisibility, protocols.ReplayPrefix})
	if c.policy.Mode != "semantic" {
		return fingerprint, true
	}
	embeddingSuffix, ok := fc.embeddingBytes(c.policy.EmbeddingRoute)
	if !ok {
		return nil, false
	}
	fingerprint = append(fingerprint, embeddingSuffix...)
	return fingerprint, true
}

func (x Request) cachedProviderHeaders() map[string][]string {
	headers := map[string][]string{}
	for _, name := range []string{"Anthropic-Version", "Anthropic-Beta", "OpenAI-Organization", "OpenAI-Project", "OpenAI-Beta", "X-OLP-Client-Contract"} {
		if v := x.Headers.Values(name); len(v) > 0 {
			headers[name] = v
		}
	}
	return headers
}

func (x Request) cachedEncoding() string {
	if x.Unary || x.Family != wire.Embeddings {
		return ""
	}
	return cmp.Or(protocols.EmbeddingEncoding(x.Parsed, nil), "float")
}

func (s *Service) searchCache(ctx context.Context, c *State, x Request, address cacheAddress) cacheSearch {
	exact, err := s.exactCache(ctx, c, address)
	if err != nil {
		return cacheSearch{bypass: true, reason: usage.CacheLookupUnavailable}
	}
	if c.policy.Mode != "semantic" || exact.entry != nil {
		return exact
	}
	vector, vectorSpace, err := s.embedding(ctx, x, c.policy.EmbeddingRoute, address.query)
	ticket := exact.ticket
	ticket.VectorSpace = vectorSpace
	if err != nil {
		return cacheSearch{ticket: ticket, vector: vector, bypass: true}
	}
	if c.controls.NoCache {
		return cacheSearch{ticket: ticket, vector: vector}
	}
	lookup, cancel := context.WithTimeout(ctx, cacheReadTimeout)
	defer cancel()
	entry, similarity, err := s.backend.Nearest(lookup, ticket, vector, c.policy, c.controls)
	if err != nil {
		return cacheSearch{ticket: ticket, vector: vector, bypass: true}
	}
	if entry == nil {
		return cacheSearch{ticket: ticket, vector: vector}
	}
	return cacheSearch{ticket: ticket, vector: vector, entry: entry, similarity: &similarity}
}

func (s *Service) exactCache(ctx context.Context, c *State, address cacheAddress) (cacheSearch, error) {
	lookup, cancel := context.WithTimeout(ctx, cacheReadTimeout)
	defer cancel()
	if c.controls.NoCache {
		ticket, err := s.backend.Begin(lookup, address.space, address.encoded)
		if err != nil {
			return cacheSearch{}, err
		}
		return cacheSearch{ticket: ticket, reason: usage.CacheLookupRefresh}, nil
	}
	ticket, entry, err := s.backend.Lookup(lookup, address.space, address.encoded, c.controls)
	return cacheSearch{ticket: ticket, entry: entry}, err
}

func (subject cacheSubject) replays(entry *cache.Entry, operation string) (cacheMetadata, bool) {
	var metadata cacheMetadata
	if json.Unmarshal(entry.Metadata, &metadata) != nil {
		return metadata, false
	}
	produced := metadata.ProviderID == subject.attempt.ProviderID && metadata.ProviderRevisionID == subject.provider.RevisionID && metadata.UpstreamModel == subject.attempt.UpstreamModel
	metered := metadata.UsageComplete && (metadata.Usage != nil || operation == "moderation")
	return metadata, produced && metered
}

func (s *Service) cacheHitSpend(x Request, subject cacheSubject, metadata cacheMetadata) (string, string) {
	attempt, provider := subject.attempt, subject.provider
	fact := events.AttemptFact{Class: events.ClassSuccess, Status: 200, Usage: metadata.Usage, UsageObserved: metadata.Usage != nil, UsageComplete: metadata.UsageComplete}
	used := events.AttemptUsage(&fact, x.Operation)
	at := x.Now()
	cost, priced := cacheHitCost(x, attempt, used, at)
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

func cacheHitCost(x Request, attempt routing.Attempt, used usage.AttemptUsage, at time.Time) (rates.Cost, bool) {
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
