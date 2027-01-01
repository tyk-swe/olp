package kernel

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/resources"
)

// Three kinds of header describe a response beyond what the upstream said.
// Every key reports its remaining request and token allowance in the family its
// surface's SDKs already read, so a client can pace itself; every dispatched
// request or fallback reports safe failover telemetry on both success and
// pre-commit error responses; and a key whose policy sets response_metadata
// also learns which provider, upstream model, route revision, and (on
// non-streaming success) cost served the request. All are written before the
// response is committed, from what admission and the attempt loop already hold,
// and none costs a round trip.

const (
	headerAttempts           = "X-Olp-Attempts"
	headerRetries            = "X-Olp-Retries"
	headerFallbacks          = "X-Olp-Fallbacks"
	headerFallbackReason     = "X-Olp-Fallback-Reason"
	headerOverheadDurationMs = "X-Olp-Overhead-Duration-Ms"
	headerRouteRevision      = "X-Olp-Route-Revision"
	headerProvider           = "X-Olp-Provider"
	headerUpstreamModel      = "X-Olp-Upstream-Model"
	headerCost               = "X-Olp-Cost"
)

const HeaderMutationStatus = "X-OLP-Mutation-Status"

func (x *Run) attemptTotal() int {
	if x.Accounting.cache.Hit() {
		return x.Accounting.attemptCount
	}
	return max(x.Accounting.attemptCount, len(x.Accounting.facts))
}

func (x *Run) hasFailoverTelemetry() bool {
	return x.attemptTotal() > 0 || len(x.Plan.Budget.fallbacks) > 0
}

func (x *Run) retryCount() int64 {
	var retries int64
	for _, fact := range x.Accounting.facts {
		if fact.Retry > 0 {
			retries++
		}
	}
	if x.Accounting.attemptCount > len(x.Accounting.facts) && x.Accounting.attemptRetry > 0 {
		retries++
	}
	return retries
}

func (x *Run) overheadDurationMs() int64 {
	if x.Identity.startedAt.IsZero() {
		return 0
	}
	now := x.Identity.currentTime()
	total := now.Sub(x.Identity.startedAt)
	var upstream time.Duration
	for _, fact := range x.Accounting.facts {
		if fact.Duration > 0 {
			upstream += fact.Duration
		}
	}
	if x.Accounting.attemptCount > len(x.Accounting.facts) && !x.Accounting.attemptStartedAt.IsZero() {
		if inflight := now.Sub(x.Accounting.attemptStartedAt); inflight > 0 {
			upstream += inflight
		}
	}
	overhead := total - upstream
	if overhead < 0 {
		return 0
	}
	return overhead.Milliseconds()
}

func (x *Run) fallbackReason() string {
	if len(x.Plan.Budget.fallbacks) == 0 {
		return ""
	}
	var seen []string
	for _, step := range x.Plan.Budget.fallbacks {
		for _, condition := range step.Conditions {
			if condition != "" && !slices.Contains(seen, condition) {
				seen = append(seen, condition)
			}
		}
	}
	return strings.Join(seen, ",")
}

func (x *Run) failoverHeaders(l *fault.HeaderList, text []byte) []byte {
	text = l.Integer(text, headerAttempts, int64(x.attemptTotal()))
	text = l.Integer(text, headerRetries, x.retryCount())
	text = l.Integer(text, headerFallbacks, int64(len(x.Plan.Budget.fallbacks)))
	if reason := x.fallbackReason(); reason != "" {
		text = l.Str(text, headerFallbackReason, reason)
	}
	text = l.Integer(text, headerOverheadDurationMs, x.overheadDurationMs())
	return text
}

func (x *Run) attemptUpstreamModel() string {
	if x.Accounting.attemptModel != "" {
		return x.Accounting.attemptModel
	}
	if x.Accounting.cache.Hit() || len(x.Accounting.facts) == 0 || x.Accounting.attemptVendor == "" {
		return ""
	}
	return x.Accounting.facts[len(x.Accounting.facts)-1].UpstreamModel
}

func (x *Run) metadataHeaders(l *fault.HeaderList, text []byte, includeCost, hasTelemetry bool) []byte {
	if !hasTelemetry {
		if !x.Accounting.cache.Hit() {
			return text
		}
		text = l.Integer(text, headerAttempts, int64(x.Accounting.attemptCount))
	}
	if x.Plan.Leg.Route != nil && x.Plan.Leg.Route.RevisionID != "" {
		text = l.Str(text, headerRouteRevision, x.Plan.Leg.Route.RevisionID)
	}
	// A provider that has no vendor, as a plugin's has none, names no one.
	if x.Accounting.attemptVendor != "" {
		text = l.Str(text, headerProvider, x.Accounting.attemptVendor)
	}
	if model := x.attemptUpstreamModel(); model != "" {
		text = l.Str(text, headerUpstreamModel, model)
	}
	if !includeCost {
		return text
	}
	if cost, ok := x.evidence().ResponseCost(); ok {
		text = l.Str(text, headerCost, cost.String())
	}
	return text
}

func (x *Run) captureHeaders(h http.Header) {
	if value := x.Accounting.captureResolution.HeaderValue(); value != "" {
		h.Set(captureHeader, value)
	}
}

// ResponseHeaders adds what a successful response says about the key's
// allowance, safe failover telemetry, and, for a key that opted in, about how
// it was served, to the headers that are about to be committed with it. It runs
// before every success WriteHeader, and for a stream before its first frame:
// the attempt that serves a stream has been recorded on the execution by then,
// though its fact has not.
//
// The allowance is the one the key's admission reservation measured, at that
// time: the reset is counted down to now, but the counts are not read again.
// A key that limits nothing, a request that was admitted without a reservation,
// and a surface with no rate-limit headers add none.
func (x *Run) ResponseHeaders(h http.Header, streamed bool) {
	x.Accounting.reasoning.Headers(h)
	if x.Accounting.reasoning.Private() {
		x.Accounting.cache.Discard()
	}
	x.Accounting.cache.Headers(h)
	x.captureHeaders(h)
	x.guardrailHeaders(h, streamed, false)
	surface, state := x.Identity.clientSurface(), x.Accounting.lease.RateState()
	reset := x.Accounting.lease.RateReset()
	if lease := x.Accounting.cache.RateLease(); lease != nil {
		state = withCacheRequestAllowance(state, lease.RateState())
		if !state.LimitsTokens() {
			reset = lease.RateReset()
		}
	}
	hasTelemetry := x.hasFailoverTelemetry()
	hasMetadata := x.Accounting.responseMetadata && (hasTelemetry || x.Accounting.cache.Hit())
	hasRate := fault.ReportsRate(surface) && state.Limited()
	if !hasTelemetry && !hasMetadata && !hasRate {
		return
	}
	var (
		buf  fault.HeaderBuffer
		list fault.HeaderList
	)
	text := list.Rate(buf[:0], surface, state, reset)
	if hasTelemetry {
		text = x.failoverHeaders(&list, text)
	}
	if hasMetadata {
		text = x.metadataHeaders(&list, text, !streamed, hasTelemetry)
	}
	list.Apply(h, text)
}

// ErrorHeaders adds failover telemetry and, when response_metadata is enabled,
// provider-identifying headers to a pre-commit error response before
// WriteHeader runs. Pre-dispatch rejections where no attempt or fallback ran
// add nothing.
func (x *Run) ErrorHeaders(h http.Header) {
	if x == nil {
		return
	}
	x.captureHeaders(h)
	x.guardrailHeaders(h, false, false)
	if !x.hasFailoverTelemetry() {
		return
	}
	var (
		buf  fault.HeaderBuffer
		list fault.HeaderList
	)
	text := x.failoverHeaders(&list, buf[:0])
	if x.Accounting.responseMetadata {
		text = x.metadataHeaders(&list, text, false, true)
	}
	list.Apply(h, text)
}

// WriteSurfaceError applies pre-commit error headers from x when non-nil
// before writing the surface-formatted error response.
func (x *Run) WriteSurfaceError(w http.ResponseWriter, e *fault.Error, surface string) {
	if x != nil {
		x.ErrorHeaders(w.Header())
	}
	fault.WriteSurfaceError(w, e, surface)
}

// withCacheRequestAllowance reports the request counts a cache-aware admission
// reserved separately. The window end follows them when no token lease states one.
func withCacheRequestAllowance(state, requests limits.RateState) limits.RateState {
	merged := state
	merged.RequestLimit = requests.RequestLimit
	merged.RequestRemaining = requests.RequestRemaining
	if !state.LimitsTokens() {
		merged.ResetAt = requests.ResetAt
	}
	return merged
}

func (x *Run) StreamWriter(w http.ResponseWriter) *fault.StreamWriter {
	return &fault.StreamWriter{W: w, Family: x.Identity.family, JSONArray: x.Input.jsonArray, Headers: &fault.StreamHeaders{
		Opening: func(header http.Header) { x.ResponseHeaders(header, true) },
		Closing: func(header http.Header, committed bool) { x.guardrailHeaders(header, true, committed) },
		Error:   func(header http.Header) { x.ErrorHeaders(header) },
	}}
}

func responseResourceKind(x *Run) string {
	if x.Plan.Strict() {
		return resources.KindStrictResponse
	}
	return resources.KindResponse
}

func (x *Run) responseIdentity(fact *events.AttemptFact) resources.NativeIdentity {
	var credential *string
	if fact.CredentialID != "" {
		credential = &fact.CredentialID
	}
	return resources.NativeIdentity{Kind: responseResourceKind(x), APIKeyID: x.Caller.keyID,
		RouteSlug: x.Plan.Leg.Route.Slug, ProviderID: fact.ProviderID, ProviderRevisionID: fact.ProviderRevisionID,
		RouteRevisionID: x.Plan.Leg.Route.RevisionID, TargetID: fact.TargetID, SlotID: fact.SlotID,
		CredentialID: credential}
}

func (s *Settlement) responseBinding(x *Run, fact *events.AttemptFact) *refs.Response {
	if !x.Bindings.providerState {
		return nil
	}
	spec := refs.ResponseSpec{
		Identity: x.responseIdentity(fact), Model: fact.UpstreamModel, Previous: refs.PreviousResponse(x.Bindings.pin),
	}
	if x.model.generation.parsed.Route != spec.Identity.RouteSlug {
		target, _ := routeTarget(x.Plan.Leg.Route, fact.TargetID)
		spec.TargetPattern = target.ProviderModel
	}
	if x.Plan.Strict() {
		spec.Receipt = x.preparation().factEvidence(fact).receipt
	}
	if refs.BackgroundRequested(x.model.generation.parsed) {
		spec.Pending = func(current *events.AttemptFact) (*events.Deferred, json.RawMessage, error) {
			return s.pendingGeneration(x, current)
		}
	}
	return s.Refs.Response(x.model.generation.parsed, spec)
}

func (x *Accounting) bindResponseUsage(response *refs.Response, fact *events.AttemptFact) {
	if deferred := response.Deferred(); deferred != nil {
		x.deferred = deferred
		fact.GenerationUsageDeferred = true
	}
}

func (s *Settlement) mapStoredResponse(ctx context.Context, x *Run, body []byte, doc oif.Document) ([]byte, oif.Document, *fault.Error) {
	fact := x.Accounting.LastAttemptFact()
	if fact == nil {
		return body, doc, nil
	}
	response := s.responseBinding(x, fact)
	mapped, mappedDoc, failure := response.Store(ctx, body, doc, fact)
	x.Accounting.bindResponseUsage(response, fact)
	if fact.GenerationUsageDeferred {
		fact.RecordEvidence(false)
	}
	return mapped, mappedDoc, failure
}
