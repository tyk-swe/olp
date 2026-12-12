package media

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

func videoCreateUsage(request *media.Request) quota.FixedUsageBound {
	if request == nil {
		return quota.FixedUsageBound{}
	}
	seconds, video := request.VideoSeconds()
	if !video {
		return quota.FixedUsageBound{}
	}
	return quota.FixedUsageBound{
		Bounded: true,
		Usage: usage.AttemptUsage{
			Evidence:        usage.EvidenceUnobservedComplete,
			UsageQuantities: usage.UsageQuantities{MediaUnits: &seconds},
		},
	}
}

func (s surface) readVideoCreate(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority) (*staging.Form, *media.Request, *fault.Error) {
	form, parseError := s.pinned.ParseMultipartForm(w, r, authority.ID, media.DefaultVideoReferenceLimit, 1)
	if parseError != nil {
		return nil, nil, parseError
	}
	request, failure := media.DecodeVideoCreate(form)
	if failure != nil {
		form.Cleanup()
		return nil, nil, mediaError(failure)
	}
	return form, request, nil
}

func (s surface) createVideoJob(w http.ResponseWriter, r *http.Request, x *kernel.Run, authority keyauthority.Authority, form *staging.Form, request *media.Request) {
	defer s.cleanupUploads(request)
	configureMediaCall(x, request, nil)

	jobID := ids.New()
	x.Plan.SetAffinity([]byte(jobID))
	if e := s.prepareMedia(r.Context(), x, authority, request); e != nil {
		form.Cleanup()
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	form.Disarm()
	target, e := s.kernel.Execute.FirstPlannedTarget(x)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}

	ctx, cancel := x.RouteContext(r.Context())
	defer cancel()
	if e = s.kernel.Entry.ReserveAttemptKeyCosted(ctx, x, authority, target.Attempt); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	defer s.kernel.Settle.SettleAdmission(ctx, x)

	deadline, _ := ctx.Deadline()
	hold, e := target.Admit(ctx, quota.CombinedDemand(x.Input.Estimate()), deadline)
	if hold == nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	defer hold.Settle(ctx)

	reserved, jobErr := s.deps.Store.Reserve(ctx, videoReservation(x, authority, target.Attempt, hold.Slot, jobID, deadline))
	if jobErr != nil {
		hold.Release(ctx)
		s.kernel.Entry.Refuse(x, w, jobError(jobErr))
		return
	}
	s.submitVideo(ctx, w, x, request, hold, reserved, deadline)
}

func videoReservation(x *kernel.Run, authority keyauthority.Authority, attempt routing.Attempt, slot routing.Slot, jobID string, deadline time.Time) jobs.Reservation {
	return jobs.Reservation{
		ID:                  jobID,
		StrictContract:      x.Plan.Strict(),
		RuntimeGenerationID: x.Snapshot().Generation().ID,
		ProviderRevisionID:  attempt.ProviderRevisionID,
		APIKeyID:            authority.ID,
		ProviderID:          attempt.ProviderID,
		UpstreamModel:       attempt.UpstreamModel,
		RouteSlug:           x.Plan.Leg.Route.Slug,
		Surface:             "openai",
		CredentialVersionID: slot.CredentialID,
		SlotID:              slot.ID,
		StaleAfter:          deadline.Add(jobs.LeaseSlack),
	}
}

func (s surface) submitVideo(ctx context.Context, w http.ResponseWriter, x *kernel.Run, request *media.Request, hold *kernel.SingleAttempt, reserved jobs.Record, deadline time.Time) {
	dispatchCtx, dispatchCancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer dispatchCancel()
	result, dispatchFailure := kernel.ExecuteSingle(hold, func(attempt routing.Attempt, provider *routing.Provider, slot routing.Slot, fact events.AttemptFact) (events.AttemptFact, *transport.Result, *kernel.AttemptFailure) {
		return s.mediaAttempt(dispatchCtx, w, x, request, attempt, provider, slot, fact)
	})
	commitCtx, stopCommit := refs.CommitContext(ctx)
	defer stopCommit()
	if dispatchFailure != nil {
		s.deps.Jobs.Abandon(commitCtx, reserved.ID, dispatchFailure.Class() == kernel.ClassAmbiguous)
		s.failMediaOutcome(x, w, dispatchFailure)
		return
	}
	if attachErr := s.attachCreated(commitCtx, x, reserved, result); attachErr != nil {
		defer s.kernel.Settle.Finish(x, &kernel.Outcome{Err: attachErr, Committed: true}, attachErr.Status)
		fault.WriteSurfaceError(w, attachErr, "openai")
		return
	}
	delivered := s.writeMediaResult(w, x, request, result, http.StatusCreated, reserved.ID)
	s.kernel.Settle.Finish(x, &delivered.outcome, delivered.status)
}

func (s surface) attachCreated(ctx context.Context, x *kernel.Run, reserved jobs.Record, result *transport.Result) *fault.Error {
	err := s.deps.Jobs.Attach(ctx, reserved, mediaVideo(result), &jobs.Caller{Secret: x.CallerSecret, Sensitive: x.Accounting.SensitiveRef()})
	if err == nil {
		return nil
	}
	if rejected, ok := errors.AsType[*jobs.Rejected](err); ok {
		return fault.ServerError(http.StatusBadGateway, "provider_protocol_error", rejected.Message)
	}
	return fault.ServerError(http.StatusServiceUnavailable, "media_job_create_reconciliation_pending", "The video creation is being reconciled; check the job status shortly.")
}
