package kernel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/surface"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type Run struct {
	mu         sync.Mutex
	Identity   Identity
	Caller     Principal
	Input      Input
	Plan       RoutePlan
	Pricing    Pricing
	Bindings   Bindings
	Accounting Accounting

	lineage          lineage
	callerCredential *callerCredential
	model            modelInput
}

type Input struct {
	body          *ingress.MeasuredBody
	mode          string
	jsonArray     bool
	estimate      int64
	sizedInput    *int64
	strictServing func(targetID string) (oif.ServingIdentity, bool)
	semantics     semantics
}

type modelInput struct {
	prompt     *usage.PromptReference
	workflow   *workflow.Run
	unary      *unaryCall
	generation generationCall
}

type Principal struct {
	actor         string
	keyID         string
	budgetGroupID *string
	authority     authority.Authority
	attribution   map[string]string
	endUserDigest string
	userID        string
}

type lineage struct {
	origin               usage.Origin
	parent               string
	priority             string
	evaluatorGuardrailID string
	internalModel        bool
}

type initialPlan struct {
	operation, surface, ingress string
	mode                        string
	jsonArray                   bool
	semantics                   semantics
	plan                        RoutePlan
	pricing                     Pricing
	retained                    pinned.Operation
	model                       modelInput
}

func newRun(req incoming, family wire.Format, caller Principal, origin lineage, start initialPlan) *Run {
	return &Run{
		Identity: req.base.identify(family, start.operation, start.surface, start.ingress),
		Caller:   caller, lineage: origin, callerCredential: req.callerCredential,
		Input: Input{body: req.body, mode: start.mode, jsonArray: start.jsonArray, semantics: start.semantics},
		Plan:  start.plan, Pricing: start.pricing, Bindings: Bindings{retained: start.retained}, model: start.model,
	}
}

const noFamily wire.Format = ""

type semantics struct {
	semanticHeaders      http.Header
	semanticQuery        url.Values
	semanticQueryInvalid bool
}

func readSemantics(r *http.Request) semantics {
	if r.URL.RawQuery == "" {
		return semantics{semanticHeaders: semanticHeaders(r.Header)}
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	return semantics{semanticHeaders: semanticHeaders(r.Header), semanticQuery: query, semanticQueryInvalid: err != nil}
}

type Pricing struct {
	currentCommitments *routing.View
	commitmentsAt      time.Time
	cardPinned         bool
	cardRev            *rates.RoutingCardRevision
	routingInputs      *signals.Inputs
	fixedUsage         *routing.PricingInput
}

type generationCall struct {
	controls     *mcp.WorkflowControls
	parsed       *wire.Request
	approval     json.RawMessage
	noLog        bool
	resources    *refs.Bindings
	emit         wire.Emit
	continuation *refs.Continuation
}

func (x *Run) dropIngressQuery() *fault.Error {
	badParam, message := surface.StripNonSemanticQuery(x.Identity.clientSurface(), x.Input.semantics.semanticQuery)
	if badParam != "" {
		return fault.InvalidRequest("invalid_request", message, &badParam)
	}
	return nil
}

func (x *Identity) Family() wire.Format { return x.family }

func (x *Input) SetMode(mode string) { x.mode = mode }

func (x *Input) SetEstimate(tokens int64, sized *int64) {
	x.estimate = tokens
	if sized != nil {
		x.sizedInput = sized
	}
}

func (x *Input) Estimate() int64 { return x.estimate }

func (x *RoutePlan) SetAffinity(affinity []byte) { x.Leg.affinity = affinity }

func (x *Input) SetStrictServing(fn func(targetID string) (oif.ServingIdentity, bool)) {
	x.strictServing = fn
}

func (x *Pricing) SetFixedUsage(bound routing.PricingInput) { x.fixedUsage = &bound }

func (x *Input) SemanticQuery() (url.Values, bool) {
	return x.semantics.semanticQuery, x.semantics.semanticQueryInvalid
}

func (x *Accounting) MarkDispatched() { x.dispatched = true }

func (x *Accounting) NoteDispatchFailure(failure *AttemptFailure) {
	x.dispatched = failure == nil || failure.dispatched
}

func (x *Accounting) NoteAttempt(fact events.AttemptFact) {
	x.facts = append(x.facts, fact)
	x.attemptCount, x.attemptVendor, x.attemptModel = len(x.facts), fact.VendorID, fact.UpstreamModel
}

func (x *Accounting) RecordAttempt(fact *events.AttemptFact, dispatched bool) {
	x.dispatched = x.dispatched || dispatched
	if fact != nil {
		x.facts = append(x.facts, *fact)
	}
}

func (x *Accounting) SummarizeAttemptVendors() {
	x.attemptCount, x.attemptVendor, x.attemptModel = len(x.facts), "", ""
	if len(x.facts) == 0 {
		return
	}
	x.attemptVendor = x.facts[0].VendorID
	x.attemptModel = x.facts[0].UpstreamModel
	for _, fact := range x.facts[1:] {
		if fact.VendorID != x.attemptVendor {
			x.attemptVendor = ""
		}
		if fact.UpstreamModel != x.attemptModel {
			x.attemptModel = ""
		}
	}
}

func (x *Identity) StartAttemptTrace(ctx context.Context, providerKind, revisionID, model string) (context.Context, *telemetry.AttemptTrace) {
	return x.trace.Attempt(ctx, providerKind, revisionID, model)
}

func (x *Accounting) SensitiveRef() *egress.Sensitive { return &x.sensitive }

func (x *Run) IsCallerCredential(provider *routing.Provider) bool {
	return provider.CredentialSource == "caller" && x.lineage.origin != "probe"
}

func (x *Pricing) RoutingInputs() *signals.Inputs { return x.routingInputs }

func (x *Identity) StartedAt() time.Time { return x.startedAt }

func (x *Run) CheckBody(route *routing.Route) *fault.Error {
	return checkBody(x.Identity.release, x.Input.body, route)
}

func checkBody(rel *release.Release, body *ingress.MeasuredBody, route *routing.Route) *fault.Error {
	if route == nil || body == nil {
		return nil
	}
	// Retained resources may return a historical serving route; ingress policy
	// comes from the request's pinned release.
	if rel != nil {
		if snapshot := rel.Snapshot(); snapshot != nil {
			if current, ok := snapshot.LookupRoute(route.Slug); ok {
				if current.ExceedsBodyLimit(body.Size()) {
					return ingress.BodyTooLarge()
				}
				return nil
			}
		}
	}
	if route.MaxBodyBytes != nil && body.Size() > *route.MaxBodyBytes {
		return ingress.BodyTooLarge()
	}
	return nil
}

func semanticHeaders(header http.Header) http.Header {
	names := [...]string{"X-Olp-Cache", "X-Olp-End-User", "X-Olp-Attribution", "X-Olp-Agent-Identity", "X-Olp-Delegating-Key", callerCredentialHeader}
	if !connectors.CallerHeadersNeedNormalization(header) && !slices.ContainsFunc(names[:], func(name string) bool {
		_, present := header[name]
		return present
	}) {
		return header
	}
	filtered := header.Clone()
	for _, name := range names {
		filtered.Del(name)
	}
	connectors.NormalizeCallerHeaders(filtered)
	return filtered
}

func (x *Principal) ResourceCall() bool { return x.actor == "api_key_resource" }

func (x *Input) Mode() string { return x.mode }

func (x *Accounting) Dispatched() bool { return x.dispatched }

func (x *Principal) Authority() authority.Authority { return x.authority }

func (x *Principal) KeyID() string { return x.keyID }

func (x *Run) RoutingControls(r *http.Request, authority authority.Authority) *fault.Error {
	var e *fault.Error
	x.Plan.preferences, x.lineage.priority, e = routingControls(r, authority.Policy)
	return e
}

func (x *Run) Priority() string { return x.lineage.priority }

func (x *Input) SessionEstimate() { x.estimate = quota.ResourceEstimate }

func (x *Accounting) LastAttemptFact() *events.AttemptFact {
	if len(x.facts) == 0 {
		return nil
	}
	return &x.facts[len(x.facts)-1]
}

func (x *Input) SizedBody(bodyBytes int) {
	sized := int64(bodyBytes) / 4
	x.estimate, x.sizedInput = max(quota.ResourceEstimate, sized), &sized
}

func (x *Accounting) Sensitive() egress.Sensitive { return x.sensitive }
