package kernel

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/limits"
)

// Two kinds of header describe a response beyond what the upstream said. Every
// key reports its remaining request and token allowance in the family its
// surface's SDKs already read, so a client can pace itself; a key whose policy
// sets response_metadata also learns how the gateway served the request. Both
// are written before the response is committed, from what admission and the
// attempt loop already hold, and neither costs a round trip.

const (
	headerAttempts      = "X-Olp-Attempts"
	headerRouteRevision = "X-Olp-Route-Revision"
	headerProvider      = "X-Olp-Provider"
	headerCost          = "X-Olp-Cost"
)

const HeaderMutationStatus = "X-OLP-Mutation-Status"

func (x *Run) metadataHeaders(l *fault.HeaderList, text []byte, streamed bool) []byte {
	if x.Accounting.attemptCount == 0 && !x.Accounting.cache.Hit() {
		return text
	}
	text = l.Integer(text, headerAttempts, int64(x.Accounting.attemptCount))
	if x.Plan.Leg.Route != nil && x.Plan.Leg.Route.RevisionID != "" {
		text = l.Str(text, headerRouteRevision, x.Plan.Leg.Route.RevisionID)
	}
	// A provider that has no vendor, as a plugin's has none, names no one.
	if x.Accounting.attemptVendor != "" {
		text = l.Str(text, headerProvider, x.Accounting.attemptVendor)
	}
	if streamed {
		return text
	}
	if cost, ok := x.evidence().ResponseCost(); ok {
		text = l.Str(text, headerCost, cost.String())
	}
	return text
}

// responseHeaders adds what a successful response says about the key's
// allowance and, for a key that opted in, about how it was served, to the
// headers that are about to be committed with it. It runs before every success
// WriteHeader, and for a stream before its first frame: the attempt that serves
// a stream has been recorded on the execution by then, though its fact has not.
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
	x.guardrailHeaders(h, streamed, false)
	surface, state := x.Identity.clientSurface(), x.Accounting.lease.RateState()
	reset := x.Accounting.lease.RateReset()
	if lease := x.Accounting.cache.RateLease(); lease != nil {
		state = withCacheRequestAllowance(state, lease.RateState())
		if !state.LimitsTokens() {
			reset = lease.RateReset()
		}
	}
	if !x.Accounting.responseMetadata && (!fault.ReportsRate(surface) || !state.Limited()) {
		return
	}
	var (
		buf  fault.HeaderBuffer
		list fault.HeaderList
	)
	text := list.Rate(buf[:0], surface, state, reset)
	if x.Accounting.responseMetadata {
		text = x.metadataHeaders(&list, text, streamed)
	}
	list.Apply(h, text)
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
	return &fault.StreamWriter{W: w, Family: x.Identity.family, Headers: &fault.StreamHeaders{
		Opening: func(header http.Header) { x.ResponseHeaders(header, true) },
		Closing: func(header http.Header, committed bool) { x.guardrailHeaders(header, true, committed) },
	}}
}
