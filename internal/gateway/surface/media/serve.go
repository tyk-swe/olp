package media

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	mediacontract "github.com/tyk-swe/olp/internal/connectors/contracts/media"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/routing"
)

const mediaMultipartTokens = 2000

type encodedMedia struct {
	call      *media.UpstreamCall
	effective *media.Request
	template  *mediacontract.Template
	bound     mediacontract.Bound
}

func configureMediaCall(x *kernel.Run, request *media.Request, sized *int64) {
	x.Input.SetMode(request.Mode())
	if sized != nil {
		x.Input.SetEstimate(*sized+1, sized)
	}
	switch request.Op() {
	case media.OpImageEdit, media.OpImageVariation, media.OpVideoCreate:
		x.Input.SetEstimate(mediaMultipartTokens, nil)
	case media.OpTranscription, media.OpTranslation:
		x.Input.SetEstimate(1500, nil)
	}
	x.Pricing.SetFixedUsage(videoCreateUsage(request))
	x.Input.SetStrictServing(func(targetID string) (oif.ServingIdentity, bool) {
		template, found := x.Snapshot().MediaTemplate(x.Plan.Leg.Route.Slug, targetID, string(request.Op()))
		if !found {
			return oif.ServingIdentity{}, false
		}
		return template.Serving(), true
	})
}

func (s surface) serveMedia(ctx context.Context, w http.ResponseWriter, x *kernel.Run, authority keyauthority.Authority, request *media.Request, sized *int64) {
	defer s.cleanupUploads(request)
	configureMediaCall(x, request, sized)
	if e := s.prepareMedia(ctx, x, authority, request); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	ctx, cancel := x.RouteContext(ctx)
	defer cancel()
	if e := s.kernel.Entry.ReserveRouteKey(ctx, x, authority); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	defer s.kernel.Settle.SettleAdmission(ctx, x)

	attempted := kernel.RunAttempts(ctx, s.kernel.Execute, x, kernel.AttemptAdapter[*transport.Result]{
		Demand: func(routing.Attempt, *routing.Provider) quota.TokenDemand {
			return quota.CombinedDemand(x.Input.Estimate())
		},
		Dispatch: func(ctx context.Context, attempt routing.Attempt, provider *routing.Provider, slot routing.Slot, fact events.AttemptFact) (events.AttemptFact, *transport.Result, *kernel.AttemptFailure) {
			return s.mediaAttempt(ctx, w, x, request, attempt, provider, slot, fact)
		},
	})
	if attempted.Err != nil {
		deadline, _ := ctx.Deadline()
		writer := fault.StreamWriter{W: w, Family: x.Identity.Family(), Committed: attempted.Committed, SSEErrorDeadline: deadline}
		status := writer.Finish(attempted.Err, attempted.Cancelled)
		s.kernel.Settle.Finish(x, &kernel.Outcome{Err: attempted.Err, Committed: attempted.Committed, Cancelled: attempted.Cancelled}, status)
		return
	}
	if _, isEvents := attempted.Result.Payload.(transport.Events); isEvents {
		s.kernel.Settle.Finish(x, &kernel.Outcome{Committed: attempted.Committed}, http.StatusOK)
		return
	}
	delivered := s.writeMediaResult(w, x, request, attempted.Result, http.StatusOK, "")
	s.kernel.Settle.Finish(x, &delivered.outcome, delivered.status)
}

func (s surface) prepareMedia(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, request *media.Request) *fault.Error {
	return s.kernel.Plan.PlanSurfaceRoute(ctx, x, authority, request.Route(), request.Op() == media.OpVideoCreate, func(ctx context.Context, x *kernel.Run) *fault.Error {
		return s.planMedia(ctx, x, request)
	})
}

func (s surface) planMedia(ctx context.Context, x *kernel.Run, request *media.Request) *fault.Error {
	if x.Snapshot().GuardrailEngine(x.Plan.Leg.Route.Slug, x.Caller.KeyID()) != nil {
		if e := x.GuardrailSurfaceGate(x.Plan.Leg.Route); e != nil {
			return e
		}
	}
	if e := s.kernel.Plan.CheckRouteFidelity(ctx, x.Plan.Leg.Route); e != nil {
		return e
	}
	snapshot := x.Snapshot()
	route := *x.Plan.Leg.Route
	if route.Fidelity.Strict() {
		if e := strictMediaContext(x); e != nil {
			return e
		}
	}
	video := request.Op() == media.OpVideoCreate
	if video && !videoLifecycle(func(op string) bool { return slices.Contains(route.Operations, op) }) {
		return fault.InvalidRequest("invalid_request", "The model `"+route.Slug+"` does not allow video lifecycle operations.", nil)
	}
	return s.kernel.Plan.SelectSurfacePlan(ctx, x, kernel.SurfacePlanRequest{
		Operation:  string(request.Op()),
		Surface:    "openai",
		Mode:       x.Input.Mode(),
		Parameters: request.ParameterNames(),
		Eligible: func(p routing.Provider, t routing.Target) error {
			if !p.Connector().Supports(string(request.Op()), "openai", x.Input.Mode()) {
				return errors.New("connector capability unavailable")
			}
			if video && !videoLifecycle(func(op string) bool { return p.Supports(t.ProviderModel, op, "openai", "unary") }) {
				return errors.New("video lifecycle capabilities unavailable")
			}
			return nil
		},
		Prepare: func(p routing.Provider, t routing.Target) (*routing.CandidatePreparation, error) {
			encoded, err := encodeMedia(x, request, snapshot, p, t.ID, t.ProviderModel)
			if err != nil {
				return nil, err
			}
			parameters, err := media.OutboundParameterNames(encoded.call, encoded.effective)
			if err != nil {
				return nil, err
			}
			return &routing.CandidatePreparation{Parameters: routing.Listed(parameters)}, nil
		},
	})
}

func encodeMedia(x *kernel.Run, request *media.Request, snapshot *routing.View, provider routing.Provider, targetID, model string) (encodedMedia, error) {
	if !x.Plan.Strict() {
		call, effective, failure := media.EncodeConfigured(request, provider.Connector(), model)
		if failure != nil {
			return encodedMedia{}, errors.New(failure.Message)
		}
		return encodedMedia{call: call, effective: effective}, nil
	}
	call, effective, failure := media.EncodeStrictConfigured(request, provider.Connector(), model)
	if failure != nil {
		return encodedMedia{}, errors.New(failure.Message)
	}
	template, ok := snapshot.MediaTemplate(x.Plan.Leg.Route.Slug, targetID, string(request.Op()))
	if !ok {
		return encodedMedia{}, errors.New("compiled strict media contract unavailable")
	}
	input, err := media.ContractInput(request, call, effective)
	if err != nil {
		return encodedMedia{}, err
	}
	bound, err := template.Bind(input)
	if err != nil {
		return encodedMedia{}, err
	}
	return encodedMedia{call: call, effective: effective, template: template, bound: bound}, nil
}

func strictMediaContext(x *kernel.Run) *fault.Error {
	query, invalid := x.Input.SemanticQuery()
	if invalid || len(query) != 0 {
		return fault.InvalidRequest("target_capability", "This native media route does not qualify caller query settings.", nil)
	}
	return strictMediaHeaders(x)
}

func strictMediaHeaders(x *kernel.Run) *fault.Error {
	for name := range x.Input.SemanticHeaders() {
		key := http.CanonicalHeaderKey(name)
		lower := strings.ToLower(key)
		if key == "Idempotency-Key" || key == "X-Idempotency-Key" || key == "X-Olp-Client-Contract" || key == "X-Olp-Route" ||
			strings.HasPrefix(lower, "openai-") || strings.HasPrefix(lower, "x-openai-") || strings.HasPrefix(lower, "anthropic-") || strings.HasPrefix(lower, "x-goog-") || strings.HasPrefix(lower, "x-amzn-") || key == "Api-Version" {
			param := "/headers/" + key
			return fault.InvalidRequest("target_capability", "This native media route does not qualify the caller's semantic header.", &param)
		}
	}
	return nil
}

func videoLifecycle(supported func(op string) bool) bool {
	return supported(string(media.OpVideoGet)) && supported(string(media.OpVideoContent)) && supported(string(media.OpVideoDelete))
}

func (s surface) cleanupUploads(request *media.Request) {
	if request == nil {
		return
	}
	for _, handle := range request.Uploads() {
		if err := s.spool.Remove(handle); err != nil {
			s.kernel.Log.Warn("media upload cleanup failed", "error", err)
		}
	}
}
