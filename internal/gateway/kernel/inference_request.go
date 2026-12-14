package kernel

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/export/capture"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/usage"
)

type Inference struct {
	Admission *quota.Admission
	Config    Config
	Gate      *ingress.Gate
	Log       *slog.Logger
	Now       func() time.Time
	Refs      *refs.Service
	Runtime   Runtime
	capture   *capture.Manager
	flow      *workflow.Engine
	guards    *guardeval.Binder
	shadows   *shadowing
	entry     *Admission
	settle    *Settlement
	executor  *Executor
	plan      *Planner
	retained  *Retained
	services  *Services
	sessions  *Sessions
}

const RequestBodyTimeout = 2 * time.Minute

type inferenceRequest struct {
	server  *Inference
	w       http.ResponseWriter
	r       *http.Request
	control *http.ResponseController
	family  wire.Format
	dialect string
	x       *Run
	end     *inferenceEnd
}

// inferenceEnd is the one thing a request writes after it is built. The
// deferred settlement reads it even when a step panics.
type inferenceEnd struct {
	out    *Outcome
	status int
}

type inferenceCaller struct {
	token     string
	authority keyauthority.Authority
	body      []byte
}

type InferenceOptions struct {
	Ingress string
	Dialect string
}

func (s *Inference) InferenceHandler(family wire.Format, options InferenceOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := s.newInferenceRequest(w, r, family, options)
		defer q.finish()
		q.serve()
	}
}

func (s *Inference) newInferenceRequest(w http.ResponseWriter, r *http.Request, family wire.Format, options InferenceOptions) inferenceRequest {
	work := initialPlan{ingress: options.Ingress, semantics: readSemantics(r)}
	if options.Dialect != "" {
		if codec, ok := registry.Lookup(options.Dialect); ok {
			work.operation, work.surface = codec.Operation.ID, "native"
		}
	}
	x := newRun(s.entry.begin(w, r), family, Principal{actor: "api_key"}, lineage{}, work)
	return inferenceRequest{
		server: s, w: w, r: r, control: http.NewResponseController(w),
		family: family, dialect: options.Dialect, x: x, end: &inferenceEnd{status: http.StatusInternalServerError},
	}
}

func (q inferenceRequest) finish() {
	q.server.settle.finishContext(q.r.Context(), q.x, q.end.out, q.end.status)
	// The budgets this request reserved are settled even when the
	// client is gone: a concurrency slot nobody releases is a slot
	// every replica keeps counting.
	q.server.settle.SettleAdmission(q.r.Context(), q.x)
	// Mirrors start once the caller's response is complete, so they
	// never add to its latency.
	if q.end.out != nil {
		q.server.mirror(q.x)
	}
}

func (q inferenceRequest) writeError(e *fault.Error) {
	if q.x.Plan.Strict() && q.x.Accounting.dispatched && e.Status >= 500 {
		copy := *e
		copy.NoRetry = true
		e = &copy
	}
	fault.WriteSurfaceError(q.w, e, q.x.Identity.clientSurface())
}

func (q inferenceRequest) refuse(e *fault.Error) {
	q.x.Accounting.Failure, q.end.status = e, e.Status
	q.writeError(e)
}

func (q inferenceRequest) fail(e *fault.Error) {
	q.end.out.Err, q.end.status = e, e.Status
	q.writeError(e)
}

func (q inferenceRequest) serve() {
	s := q.server
	if e := q.enterGate(); e != nil {
		q.refuse(e)
		return
	}
	defer s.Gate.Release(q.r.Context())
	caller, e := q.read()
	if e != nil {
		q.refuse(e)
		return
	}
	unary, err := s.selectUnary(q.x, q.family, q.dialect, caller.body, q.r.PathValue("model"), q.r.Header.Get(StateRouteHeader))
	if err != nil {
		q.refuse(fault.Request(err))
		return
	}
	if unary {
		q.end.out, q.end.status = s.serveUnary(q.w, q.r, q.x)
		return
	}
	parsed, e := q.parse(caller.body)
	if e != nil {
		q.refuse(e)
		return
	}
	if e := s.prepareContinuation(q.r.Context(), q.x); e != nil {
		q.refuse(e)
		return
	}
	if continuation := q.x.model.generation.continuation; continuation != nil && continuation.Replay != nil {
		q.replay()
		return
	}
	if e := q.plan(caller, parsed); e != nil {
		q.refuse(e)
		return
	}
	q.run(caller.authority, parsed)
}

func (q inferenceRequest) enterGate() *fault.Error {
	// A context timeout alone cannot interrupt a blocked socket read.
	if err := q.control.SetReadDeadline(time.Now().Add(RequestBodyTimeout)); err != nil {
		return fault.ServerError(http.StatusInternalServerError, "internal_error", "The request could not be read.")
	}
	if !q.server.Gate.AdmitLater(q.r.Context()) {
		return fault.Overloaded
	}
	return nil
}

func (q inferenceRequest) read() (inferenceCaller, *fault.Error) {
	s, x := q.server, q.x
	token, e := ingress.PresentedKey(q.r)
	if e != nil {
		return inferenceCaller{}, e
	}
	authority, e := s.Gate.AuthenticateRequest(q.r, token, "inference")
	if e != nil {
		return inferenceCaller{}, e
	}
	s.entry.BindAuthority(x, authority)
	x.Plan.Budget.mirrors = true
	if x.Caller.attribution, e = ingress.ParseAttribution(q.r, authority); e != nil {
		return inferenceCaller{}, e
	}
	body, e := s.Gate.ReadBody(q.r)
	if e != nil {
		return inferenceCaller{}, e
	}
	// Keep the deadline on failed reads so HTTP/1 body draining stays
	// bounded; successful uploads must not limit the inference stream.
	_ = q.control.SetReadDeadline(time.Time{})
	return inferenceCaller{token: token, authority: authority, body: body}, nil
}

func (q inferenceRequest) parse(body []byte) (*wire.Request, *fault.Error) {
	x := q.x
	parsed, e := q.decode(body)
	if e != nil {
		return nil, e
	}
	if err := protocols.ValidateInlineMedia(parsed, q.server.Config.InlineMedia); err != nil {
		return nil, fault.Request(err)
	}
	var err error
	x.model.generation.parsed, x.model.generation.approval, err = workflow.StripApproval(parsed)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", "The workflow approval could not be removed from the request.", nil)
	}
	return parsed, nil
}

func (q inferenceRequest) decode(body []byte) (*wire.Request, *fault.Error) {
	s, x, model := q.server, q.x, q.r.PathValue("model")
	switch q.family {
	case wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini, wire.GeminiStream:
		prompt, e := s.parsePrompt(x, q.family, body, model, s.plan.keyAuthorizer(x.Caller.authority))
		x.model.prompt = prompt.Reference
		if x.Input.body != nil {
			x.Input.body.Decoded = max(x.Input.body.Decoded, prompt.Decoded)
		}
		return prompt.Request, e
	case wire.Bedrock:
		parsed, err := protocols.ParseBedrockRequest(body, model, strings.HasSuffix(q.r.URL.Path, "/converse-stream"))
		if err != nil {
			return nil, fault.Request(err)
		}
		return parsed, nil
	}
	parsed, err := protocols.Parse(q.family, body, model)
	if err != nil {
		return nil, fault.Request(err)
	}
	return parsed, nil
}

func (q inferenceRequest) replay() {
	q.end.status, q.end.out = http.StatusOK, ContinuationDeliveryOutcome(q.server.replayContinuation(q.w, q.x))
	// Replaying a committed response never starts shadow inference.
	q.x.Plan.Budget.mirrors = false
}

func (q inferenceRequest) plan(caller inferenceCaller, parsed *wire.Request) *fault.Error {
	s, x, ctx := q.server, q.x, q.r.Context()
	if q.family == wire.Responses {
		if e := s.responsesStateGate(ctx, x, caller.authority, parsed); e != nil {
			return e
		}
	}
	if e := s.bindGenerationReferences(ctx, x); e != nil {
		return e
	}
	var e *fault.Error
	if x.Plan.preferences, x.lineage.priority, e = routingControls(q.r, caller.authority.Policy); e != nil {
		return e
	}
	if e := s.plan.prepare(ctx, x, s.plan.keyAuthorizer(caller.authority)); e != nil {
		return e
	}
	if e := q.prepareWorkflow(caller.token); e != nil {
		return e
	}
	if s.capture != nil && x.model.prompt == nil && x.model.workflow == nil && x.lineage.origin == "" && x.OperationName() == "generation" {
		x.Accounting.capture = s.capture.Resolve(x.captureProject(), x.Plan.named().Slug, x.Caller.keyID, x.Caller.endUserDigest, x.Identity.accountingID())
	}
	return nil
}

func (q inferenceRequest) prepareWorkflow(token string) *fault.Error {
	s, x, ctx := q.server, q.x, q.r.Context()
	if x.Plan.named().ToolExecution != "gateway" {
		return nil
	}
	engine := s.flow
	request := x.workflowRequest()
	if e := engine.Prepare(ctx, &request, x.Accounting.guard.Engine, token); e != nil {
		return e
	}
	x.model.generation.parsed, x.model.workflow = request.Parsed, request.State
	failure := engine.PrepareResume(ctx, workflowHost{s, x}, &request, x.model.generation.approval)
	x.model.generation.runLimits = request.RunLimits
	return failure
}

func (q inferenceRequest) run(authority keyauthority.Authority, parsed *wire.Request) {
	s, x := q.server, q.x
	// Admission happens once the request is understood and before any
	// provider is called, so a rejected request costs an upstream nothing.
	// The lease outlives the route deadline it is sized against: it is the
	// backstop for a replica that dies mid-request, not the deadline.
	needsTokens := x.model.workflow != nil || quota.NeedsCallerTokenEstimate(&authority, x.limitRoute())
	if needsTokens {
		x.Input.estimate = requestEstimate(x)
	} else {
		x.Input.estimate = 1
	}
	overall := time.Duration(x.Plan.named().OverallTimeout) * time.Millisecond
	// Admission is part of the same deadline as execution; starting a new
	// full deadline afterwards could outlive the concurrency reservation.
	ctx, cancel := x.RouteContext(q.r.Context())
	defer cancel()
	if e := q.admit(ctx, authority, overall, needsTokens); e != nil {
		q.refuse(e)
		return
	}
	lease, e := workflow.ReserveRun(ctx, s.Admission, x.model.workflow, x.Caller.keyID, x.model.generation.runLimits)
	if e != nil {
		q.refuse(e)
		return
	}
	defer func() {
		if err := lease.Settle(ctx, nil); err != nil {
			s.Admission.Logger().Error("release workflow concurrency", "error", err)
		}
	}()
	if e := workflow.StartRun(ctx, s.flow.Runs, x.model.workflow, authority, x.Plan.named()); e != nil {
		q.refuse(e)
		return
	}
	if x.OperationName() == "generation" {
		s.entry.observeAdmittedGeneration(x, authority)
	}
	q.respond(ctx, parsed)
}

func (q inferenceRequest) admit(ctx context.Context, authority keyauthority.Authority, overall time.Duration, needsTokens bool) *fault.Error {
	s, x := q.server, q.x
	if e := s.Gate.AwaitAdmission(ctx, x.lineage.priority); e != nil {
		return e
	}
	estimate := x.Input.estimate
	if needsTokens {
		estimate = quota.KeyReservationEstimate(x.Input.estimate, s.plan.dispatchableAttempts(x))
	}
	admitted := x.AdmissionAuthority(authority)
	if e := s.admitCacheAware(ctx, x, &admitted, estimate, overall, s.plan.costReservation(x, authority)); e != nil {
		return e
	}
	if s.Admission.Ready() && admitted.CostBudgetedForRoute(x.limitRoute()) {
		x.Accounting.holds.AccountingChecked()
	}
	return nil
}

func (q inferenceRequest) respond(ctx context.Context, parsed *wire.Request) {
	x := q.x
	if parsed.Stream && x.model.workflow == nil {
		q.stream(ctx)
		return
	}
	out := q.execute(ctx)
	q.end.out = out
	if out.Err != nil {
		q.end.status = out.Err.Status
		if out.Err.Status > 0 {
			q.writeError(out.Err)
		}
		return
	}
	if out.approval != nil {
		q.pause(parsed.Stream)
		return
	}
	if parsed.Stream && x.model.workflow != nil {
		q.streamWorkflow()
		return
	}
	q.deliver()
}

func (q inferenceRequest) execute(ctx context.Context) *Outcome {
	if q.x.model.workflow != nil {
		request := q.x.workflowRequest()
		out := q.server.flow.Execute(ctx, workflowHost{q.server, q.x}, &request)
		q.x.model.generation.parsed = request.Parsed
		return &Outcome{Completion: out.Completion, approval: out.Approval, Err: out.Err, Committed: out.Committed, Cancelled: out.Cancelled}
	}
	return q.server.executeModelStep(ctx, q.x, q.x.model.generation.parsed, q.x.Caller.authority)
}

func (q inferenceRequest) stream(ctx context.Context) {
	s, x := q.server, q.x
	sw := x.StreamWriter(q.w)
	x.model.generation.emit = func(frame []byte) error {
		err := sw.Emit(frame)
		if err == nil {
			x.Accounting.cache.CaptureFrame(frame)
			x.Delivered(s.Now())
		}
		return err
	}
	out := s.executeModelStep(ctx, x, x.model.generation.parsed, x.Caller.authority)
	q.end.out = out
	q.end.status = sw.Finish(out.Err, out.Cancelled)
}

func (q inferenceRequest) pause(streams bool) {
	s, x, end := q.server, q.x, q.end
	if !streams {
		q.w.Header().Set("Content-Type", "application/json")
		end.status = http.StatusOK
		if err := json.NewEncoder(q.w).Encode(end.out.approval); err != nil {
			end.out.Cancelled = true
		}
		return
	}
	frames, err := workflow.PauseFrames(q.family, x.Plan.named().Slug, x.Identity.accountingID(), end.out.approval, int(s.Config.MaxEventBytes), int(s.Config.MaxResponseBytes), s.Now())
	if err != nil {
		q.fail(fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The approval response could not be prepared."))
		return
	}
	q.w.Header().Set("Content-Type", "text/event-stream")
	end.status = http.StatusOK
	if _, err := q.w.Write(frames); err != nil {
		end.out.Cancelled = true
	}
}

func (q inferenceRequest) streamWorkflow() {
	x, out := q.x, q.end.out
	sw := x.StreamWriter(q.w)
	if err := sw.Emit(x.model.workflow.FinalFrames); err != nil {
		out.Err = (&AttemptFailure{class: ClassCancelled}).Fault()
		out.Cancelled = true
	} else {
		out.Committed = true
		x.Accounting.facts[len(x.Accounting.facts)-1].Committed = true
		x.Delivered(q.server.Now())
	}
	q.end.status = sw.Finish(out.Err, out.Cancelled)
}

func (q inferenceRequest) deliver() {
	if err := q.control.SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout)); err != nil {
		q.fail(fault.ServerError(http.StatusInternalServerError, "internal_error", "The response could not be written."))
		return
	}
	body, e := q.project(q.end.out.Completion.Body)
	q.end.out.Completion.Body = body
	if e != nil {
		q.fail(e)
		return
	}
	q.end.status = http.StatusOK
	q.x.deliverJSON(q.w, q.control, body, q.end.out, q.server.Now)
}

func (q inferenceRequest) project(body []byte) ([]byte, *fault.Error) {
	stored, e := q.stored(body)
	if e != nil {
		return body, e
	}
	referenced, e := q.referenced(stored)
	if e != nil {
		return stored, e
	}
	return referenced, nil
}

func (q inferenceRequest) stored(body []byte) ([]byte, *fault.Error) {
	if q.family != wire.Responses || !q.x.Bindings.providerState {
		return body, nil
	}
	return q.server.settle.mapStoredResponse(q.r.Context(), q.x, body)
}

func (q inferenceRequest) referenced(body []byte) ([]byte, *fault.Error) {
	x := q.x
	if q.family != wire.Responses || len(x.Accounting.facts) == 0 {
		return body, nil
	}
	identity := x.responseIdentity(x.Accounting.LastAttemptFact())
	mapped, err := q.server.Refs.MapResult(q.r.Context(), x.model.generation.resources, identity, body, x.Caller.authority.Policy.AllowProviderState)
	if err != nil {
		return nil, fault.ServerError(http.StatusBadGateway, "resource_affinity", "The provider returned an unowned result reference.")
	}
	return mapped, nil
}

func (x *Run) deliverJSON(w http.ResponseWriter, control *http.ResponseController, body []byte, out *Outcome, now func() time.Time) {
	w.Header().Set("Content-Type", "application/json")
	x.ResponseHeaders(w.Header(), false)
	w.WriteHeader(http.StatusOK)
	out.Committed = true
	fact := x.Accounting.LastAttemptFact()
	fact.Committed = true
	if fact.Interaction != nil {
		fact.Interaction.ClientState = usage.ClientPartial
	}
	_, err := w.Write(body)
	if err == nil {
		err = control.Flush()
	}
	if err != nil {
		out.Err = (&AttemptFailure{class: ClassCancelled}).Fault()
		out.Cancelled = true
		return
	}
	x.Delivered(now())
	if fact.Interaction != nil {
		fact.Interaction.ClientState = usage.ClientTerminal
	}
}
