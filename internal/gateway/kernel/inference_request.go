package kernel

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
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
	Admission   *quota.Admission
	Config      Config
	Gate        *ingress.Gate
	Log         *slog.Logger
	Now         func() time.Time
	Refs        *refs.Service
	Runtime     Runtime
	capture     *capture.Manager
	entry       *Admission
	plan        *Planner
	settle      *Settlement
	services    *Services
	sessions    *Sessions
	executor    *Executor
	retained    *Retained
	guards      *guardeval.Binder
	flow        *workflow.Engine
	shadows     *shadowing
	asyncGuards *asyncGuardrails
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
	Ingress   string
	Dialect   string
	JSONArray bool
}

func (s *Inference) InferenceHandler(family wire.Format, options InferenceOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := s.newInferenceRequest(w, r, family, options)
		defer q.finish()
		q.serve()
	}
}

func (s *Inference) newInferenceRequest(w http.ResponseWriter, r *http.Request, family wire.Format, options InferenceOptions) inferenceRequest {
	work := initialPlan{ingress: options.Ingress, jsonArray: options.JSONArray, semantics: readSemantics(r)}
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
	// Mirrors and async output guardrails start once the caller's response is
	// complete, so they never add to its latency.
	if q.end.out != nil {
		q.server.mirror(q.x)
		q.server.dispatchAsyncGuardrails(q.x, q.end.out)
	}
}

func (q inferenceRequest) writeError(e *fault.Error) {
	if q.x.Plan.Strict() && q.x.Accounting.dispatched && e.Status >= 500 {
		copy := *e
		copy.NoRetry = true
		e = &copy
	}
	q.x.WriteSurfaceError(q.w, e, q.x.Identity.clientSurface())
}

func (q inferenceRequest) refuse(e *fault.Error) {
	q.x.Accounting.Failure, q.end.status = e, e.SurfaceStatus(q.x.Identity.clientSurface())
	q.writeError(e)
}

func (q inferenceRequest) fail(e *fault.Error) {
	q.end.out.Err, q.end.status = e, e.SurfaceStatus(q.x.Identity.clientSurface())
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
	isUnary, parsedDoc, err := s.selectUnary(q.x, q.family, q.dialect, caller.body, q.r.PathValue("model"), q.r.Header.Get(StateRouteHeader))
	if err != nil {
		q.refuse(fault.Request(err))
		return
	}
	if isUnary {
		q.end.out, q.end.status = s.serveUnary(q.w, q.r, q.x)
		return
	}
	parsed, e := q.parse(caller.body, parsedDoc)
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

func (q inferenceRequest) parse(body []byte, doc oif.Document) (*wire.Request, *fault.Error) {
	x := q.x
	parsed, e := q.decode(body, doc)
	if e != nil {
		return nil, e
	}
	if err := protocols.ValidateInlineMedia(parsed, q.server.Config.InlineMedia); err != nil {
		return nil, fault.Request(err)
	}
	parsed, noLog, err := consumeNoLog(parsed)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", `metadata["no-log"] could not be removed from the request.`, nil)
	}
	x.model.generation.noLog = noLog
	x.model.generation.parsed, x.model.generation.approval, err = workflow.StripApproval(parsed)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", "The workflow approval could not be removed from the request.", nil)
	}
	return x.model.generation.parsed, nil
}

func (q inferenceRequest) decode(body []byte, doc oif.Document) (*wire.Request, *fault.Error) {
	s, x, model := q.server, q.x, q.r.PathValue("model")
	switch q.family {
	case wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini, wire.GeminiStream:
		var prompt ParsedRequest
		var e *fault.Error
		affinityKey := q.r.Header.Get("X-Prompt-Affinity")
		if affinityKey == "" {
			affinityKey = q.r.Header.Get("X-Session-Affinity")
		}
		if doc.Valid() {
			prompt, e = s.parsePromptDocument(x.Identity.release, x.Input.body, q.family, doc, model, s.plan.keyAuthorizer(x.Caller.authority), nil, affinityKey, x.Identity.id)
		} else {
			prompt, e = s.parsePrompt(x, q.family, body, model, s.plan.keyAuthorizer(x.Caller.authority), affinityKey)
		}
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
	var parsed *wire.Request
	var err error
	if doc.Valid() {
		parsed, err = protocols.ParseDocument(q.family, doc, model)
	} else {
		parsed, err = protocols.Parse(q.family, body, model)
	}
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
	if e := s.plan.prepareInference(ctx, x, s.plan.keyAuthorizer(caller.authority)); e != nil {
		return e
	}
	if e := q.prepareWorkflow(caller.token); e != nil {
		return e
	}
	captureOptOut, e := captureOptOutSignal(x.Identity, x.model.generation.noLog)
	if e != nil {
		return e
	}
	if s.capture != nil && x.model.prompt == nil && x.model.workflow == nil && x.lineage.origin == "" && x.OperationName() == "generation" {
		x.Accounting.capture, x.Accounting.captureResolution = s.capture.Resolve(x.captureProject(), x.Plan.named().Slug, x.Caller.keyID, x.Caller.endUserDigest, x.Identity.accountingID(), captureOptOut)
	}
	return nil
}

const captureHeader = "X-OLP-Capture"

func captureOptOutSignal(identity Identity, bodyNoLog bool) (bool, *fault.Error) {
	optedOut := false
	for _, value := range identity.captureHeader {
		for item := range strings.SplitSeq(value, ",") {
			if !strings.EqualFold(strings.TrimSpace(item), "none") {
				param := captureHeader
				return false, fault.InvalidRequest("invalid_request", `X-OLP-Capture only supports "none".`, &param)
			}
			optedOut = true
		}
	}
	return optedOut || identity.portkeyNoLog || bodyNoLog, nil
}

// consumeNoLog removes metadata["no-log"]: true from an OpenAI request and
// reports whether it was there. It is addressed to the gateway: OpenAI metadata
// holds only strings, and translated routes refuse non-empty metadata.
func consumeNoLog(parsed *wire.Request) (*wire.Request, bool, error) {
	if parsed.Family.Surface() != "openai" {
		return parsed, false, nil
	}
	meta, ok := parsed.OIF().Document().Root().Lookup("metadata")
	if !ok || meta.Kind() != oif.Object {
		return parsed, false, nil
	}
	if noLog, ok := meta.Lookup("no-log"); !ok || noLog.Raw() != "true" {
		return parsed, false, nil
	}
	pointer := "/metadata"
	if meta.Len() > 1 {
		pointer += "/no-log"
	}
	clean, err := parsed.WithoutSourceMember(pointer)
	return clean, true, err
}

func (q inferenceRequest) prepareWorkflow(token string) *fault.Error {
	s, x, ctx := q.server, q.x, q.r.Context()
	if x.Plan.named().ToolExecution != "gateway" {
		return nil
	}
	run, failure := s.flow.Prepare(ctx, workflowHost{s, x}, workflow.Request{
		Family: x.Identity.family, Parsed: x.model.generation.parsed, Named: x.Plan.named(), Snapshot: x.Snapshot(),
		Release: x.Identity.release, Authority: x.Caller.authority, Attribution: x.Caller.attribution,
		AccountingID: x.Identity.accountingID(), StartedAt: x.Identity.startedAt,
		Controls: x.model.generation.controls, Token: token, Approval: x.model.generation.approval,
	})
	if run != nil {
		x.model.generation.parsed, x.model.workflow = run.Parsed, run
	}
	return failure
}

func (q inferenceRequest) run(authority keyauthority.Authority, parsed *wire.Request) {
	s, x := q.server, q.x
	// Admission happens once the request is understood and before any
	// provider is called, so a rejected request costs an upstream nothing.
	// The lease outlives the route deadline it is sized against: it is the
	// backstop for a replica that dies mid-request, not the deadline.
	applicable := x.admissionLimits(authority)
	needsTokens := x.model.workflow != nil || applicable.TokenBudgeted()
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
	if e := q.admit(ctx, applicable, overall, needsTokens); e != nil {
		q.refuse(e)
		return
	}
	lease, e := x.model.workflow.Reserve(ctx, x.Caller.keyID)
	if e != nil {
		q.refuse(e)
		return
	}
	defer func() {
		if err := lease.Settle(ctx, nil); err != nil {
			s.Admission.Logger().Error("release workflow concurrency", "error", err)
		}
	}()
	if e := x.model.workflow.Start(ctx, authority); e != nil {
		q.refuse(e)
		return
	}
	if x.OperationName() == "generation" {
		s.entry.observeAdmittedGeneration(x, authority)
	}
	q.respond(ctx, parsed)
}

func (q inferenceRequest) admit(ctx context.Context, applicable keyauthority.ApplicableLimits, overall time.Duration, needsTokens bool) *fault.Error {
	s, x := q.server, q.x
	if e := s.Gate.AwaitAdmission(ctx, x.lineage.priority); e != nil {
		return e
	}
	estimate := x.Input.estimate
	if needsTokens {
		estimate = quota.KeyReservationEstimate(x.Input.estimate, s.plan.dispatchableAttempts(x))
	}
	if e := s.admitCacheAware(ctx, x, applicable, estimate, overall, s.plan.costReservation(x, applicable)); e != nil {
		return e
	}
	if s.Admission.Ready() && applicable.CostBudgeted() {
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
		q.end.status = out.Err.SurfaceStatus(x.Identity.clientSurface())
		if out.Err.Status > 0 {
			q.writeError(out.Err)
		}
		return
	}
	if out.Approval != nil {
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
	if run := q.x.model.workflow; run != nil {
		out := run.Execute(ctx)
		q.x.model.generation.parsed = run.Parsed
		return &out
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
	x, end := q.x, q.end
	if !streams {
		q.w.Header().Set("Content-Type", "application/json")
		end.status = http.StatusOK
		if err := json.NewEncoder(q.w).Encode(end.out.Approval); err != nil {
			end.out.Cancelled = true
		}
		return
	}
	frames, err := x.model.workflow.PauseFrames(end.out.Approval)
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
	body, doc, e := q.project(q.end.out.Completion.Body, q.end.out.Completion.Document)
	q.end.out.Completion.SetBodyDocument(body, doc)
	if e != nil {
		q.fail(e)
		return
	}
	q.end.status = http.StatusOK
	q.x.deliverJSON(q.w, q.control, body, q.end.out, q.server.Now)
}

func (q inferenceRequest) project(body []byte, doc oif.Document) ([]byte, oif.Document, *fault.Error) {
	stored, storedDoc, e := q.stored(body, doc)
	if e != nil {
		return body, doc, e
	}
	referenced, referencedDoc, e := q.referenced(stored, storedDoc)
	if e != nil {
		return stored, storedDoc, e
	}
	return referenced, referencedDoc, nil
}

func (q inferenceRequest) stored(body []byte, doc oif.Document) ([]byte, oif.Document, *fault.Error) {
	if q.family != wire.Responses || !q.x.Bindings.providerState {
		return body, doc, nil
	}
	return q.server.settle.mapStoredResponse(q.r.Context(), q.x, body, doc)
}

func (q inferenceRequest) referenced(body []byte, doc oif.Document) ([]byte, oif.Document, *fault.Error) {
	x := q.x
	if q.family != wire.Responses || len(x.Accounting.facts) == 0 {
		return body, doc, nil
	}
	identity := x.responseIdentity(x.Accounting.LastAttemptFact())
	mapped, mappedDoc, err := q.server.Refs.MapResult(q.r.Context(), x.model.generation.resources, identity, body, doc, x.Caller.authority.Policy.AllowProviderState)
	if err != nil {
		return nil, oif.Document{}, fault.ServerError(http.StatusBadGateway, "resource_affinity", "The provider returned an unowned result reference.")
	}
	return mapped, mappedDoc, nil
}

func (x *Run) deliverJSON(w http.ResponseWriter, control *http.ResponseController, body []byte, out *Outcome, now func() time.Time) {
	w.Header().Set("Content-Type", "application/json")
	x.ResponseHeaders(w.Header(), false)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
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
