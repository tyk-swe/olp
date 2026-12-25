package media

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	mediacontract "github.com/tyk-swe/olp/internal/connectors/contracts/media"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

const videoListWorkers = 12

func boundedPool(ctx context.Context, total, workers int, fn func(context.Context, int)) {
	if total <= 0 {
		return
	}
	if workers <= 0 {
		workers = videoListWorkers
	}
	workers = min(workers, total)
	if workers == 1 {
		for i := range total {
			if ctx.Err() != nil {
				return
			}
			fn(ctx, i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for {
				if ctx.Err() != nil {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= total {
					return
				}
				fn(ctx, idx)
			}
		})
	}
	wg.Wait()
}

type videoJobPlan struct {
	target   jobs.Resolved
	call     *media.UpstreamCall
	template *mediacontract.Template
	provider routing.Provider
	slot     routing.Slot
}

func (s surface) videoJobCall(ctx context.Context, x *kernel.Run, record *jobs.Record, job media.JobCall) (*transport.Result, *kernel.AttemptFailure, events.AttemptFact) {
	resolved, err := s.deps.Jobs.Target(ctx, *record)
	return s.videoJobCallWithTarget(ctx, x, record, job, resolved, err)
}

func (s surface) videoJobCallWithTarget(ctx context.Context, x *kernel.Run, record *jobs.Record, job media.JobCall, resolved jobs.Resolved, resolveErr error) (*transport.Result, *kernel.AttemptFailure, events.AttemptFact) {
	plan, fact, refusal := s.planVideoJobWithTarget(x, record, job, resolved, resolveErr, videoJobFact(record, s.kernel.Entry.Now()))
	if refusal != nil {
		return s.jobRefused(fact, refusal)
	}
	reservation, limited, skip := s.admission.ReserveTarget(ctx, &plan.provider, &plan.slot, quota.TokenDemand{}, plan.target.Timeout+jobs.LeaseSlack, "", "", 0)
	if skip {
		return s.jobRefused(fact, classedFailure(kernel.ClassLimitsUnavailable))
	}
	if limited != nil {
		return s.jobRefused(fact, kernel.RateLimitedTarget(limited))
	}
	dispatched := false
	defer func() { reservation.Settle(context.WithoutCancel(ctx), dispatched, nil) }()
	if _, deleting := job.(media.VideoDelete); deleting {
		if _, err := s.deps.Store.BeginDeletion(ctx, record.ID, jobs.Unfenced); err != nil {
			return s.jobRefused(fact, classedFailure(kernel.ClassConnect))
		}
	}
	attemptCtx, trace := x.Identity.StartAttemptTrace(ctx, string(plan.target.Config.Kind), record.ProviderRevisionID, record.UpstreamModel)
	headers := http.Header{}
	trace.InjectUpstream(headers)
	callCtx, cancel := context.WithTimeout(attemptCtx, plan.target.Timeout+jobs.LeaseSlack)
	defer cancel()
	result, failure := s.deps.Transport.Do(callCtx, plan.target.Target, plan.call, transport.Options{Strict: plan.template != nil, Headers: headers})
	dispatched = failure == nil || failure.Dispatched
	timed := fact
	timed.Duration = s.kernel.Entry.Now().Sub(fact.StartedAt)
	if failure != nil {
		return s.videoJobFailed(record, timed, failure, trace)
	}
	if plan.template != nil && strictVideoResult(plan.template, job, record, result) != nil {
		return s.videoJobBroken(timed, result, trace)
	}
	return s.videoJobSucceeded(record, timed, result, trace)
}

func videoJobFact(record *jobs.Record, now time.Time) events.AttemptFact {
	fact := events.AttemptFact{
		TargetID:           record.ID,
		ProviderID:         record.ProviderID,
		ProviderRevisionID: record.ProviderRevisionID,
		UpstreamModel:      record.UpstreamModel,
		ModelFamily:        string(estimate.FamilyOf(record.UpstreamModel)),
		Mode:               "unary",
		StartedAt:          now,
	}
	if record.CredentialVersionID != nil {
		fact.CredentialID = *record.CredentialVersionID
	}
	return fact
}

func (s surface) planVideoJobWithTarget(x *kernel.Run, record *jobs.Record, job media.JobCall, resolved jobs.Resolved, resolveErr error, started events.AttemptFact) (videoJobPlan, events.AttemptFact, *kernel.AttemptFailure) {
	if resolveErr != nil {
		return videoJobPlan{}, started, classedFailure(kernel.ClassConnect)
	}
	credited := videoCredentialFact(x, resolved.Provider, started)
	target, refusal := videoJobTarget(x, record, resolved)
	if refusal != nil {
		return videoJobPlan{}, credited, refusal
	}
	fact := credited
	fact.VendorID = resolved.Provider.VendorID
	call, encodeFailure := media.EncodeJob(job, target.Config)
	if encodeFailure != nil {
		return videoJobPlan{}, fact, classedFailure(kernel.ClassProtocol)
	}
	template, err := videoJobContract(record, target, job)
	if err != nil {
		return videoJobPlan{}, fact, classedFailure(kernel.ClassProtocol)
	}
	provider, slot := currentVideoLimits(x, resolved.Provider, resolved.Slot)
	fact.SlotID = slot.ID
	return videoJobPlan{target: target, call: call, template: template, provider: provider, slot: slot}, fact, nil
}

func videoCredentialFact(x *kernel.Run, provider routing.Provider, started events.AttemptFact) events.AttemptFact {
	if provider.CredentialSource != "caller" {
		return started
	}
	fact := started
	fact.CredentialSource, fact.CredentialID, fact.CredentialVersion = "caller", "", 0
	fact.BudgetExempt = x.CallerCostExempt()
	return fact
}

func videoJobTarget(x *kernel.Run, record *jobs.Record, resolved jobs.Resolved) (jobs.Resolved, *kernel.AttemptFailure) {
	provider := resolved.Provider
	if e := x.CheckCallerTarget(&provider, record.UpstreamModel); e != nil {
		return jobs.Resolved{}, classedFailure(kernel.ClassCredential)
	}
	sensitive := &egress.Sensitive{}
	target := resolved
	target.Sensitive = sensitive
	if provider.CredentialSource != "caller" {
		return target, nil
	}
	secret, err := x.BindCallerSecret(provider.ID, record.UpstreamModel)
	if err != nil {
		return jobs.Resolved{}, classedFailure(kernel.ClassCredential)
	}
	sensitive.Add(string(secret))
	target.Secret, target.CallerCredential = secret, true
	return target, nil
}

func videoJobContract(record *jobs.Record, target jobs.Resolved, job media.JobCall) (*mediacontract.Template, error) {
	if !record.StrictContract {
		return nil, nil
	}
	return mediacontract.Compile(mediacontract.Config{
		Provider: target.Config, ProviderID: record.ProviderID,
		RevisionID: record.ProviderRevisionID, Model: record.UpstreamModel,
		Operation: string(job.Operation()),
	})
}

func currentVideoLimits(x *kernel.Run, stored routing.Provider, storedSlot routing.Slot) (routing.Provider, routing.Slot) {
	current, ok := x.Snapshot().FindProvider(stored.ID)
	if !ok {
		return stored, storedSlot
	}
	provider := stored
	provider.Limits = current.Limits
	for _, currentSlot := range current.Slots {
		if currentSlot.ID == storedSlot.ID {
			slot := storedSlot
			slot.RequestsPerMinute = currentSlot.RequestsPerMinute
			slot.TokensPerMinute = currentSlot.TokensPerMinute
			slot.InputTokensPerMinute = currentSlot.InputTokensPerMinute
			slot.OutputTokensPerMinute = currentSlot.OutputTokensPerMinute
			slot.MaxConcurrency = currentSlot.MaxConcurrency
			return provider, slot
		}
	}
	return provider, storedSlot
}

func (s surface) videoJobFailed(record *jobs.Record, timed events.AttemptFact, failure *transport.Failure, trace *telemetry.AttemptTrace) (*transport.Result, *kernel.AttemptFailure, events.AttemptFact) {
	fact := timed
	fact.Class = mediaClass(failure)
	fact.Status = failure.Status
	if failure.RetryAfter > 0 {
		retry := failure.RetryAfter
		fact.RetryAfter = &retry
	}
	f := kernel.NewAttemptFailure(kernel.AttemptFailureSpec{
		Class:      mediaClass(failure),
		Status:     failure.Status,
		RetryAfter: failure.RetryAfter,
		Upstream:   failure.Upstream,
		Dispatched: failure.Dispatched,
		Acceptance: upstream.Evidence{Reached: failure.Dispatched, Status: failure.Status}.Acceptance(),
	})
	fact.RecordEvidence(f.BillingUncertain())
	s.kernel.Execute.RecordProviderHealth(record.ProviderID, fact, false)
	trace.Finish(fact.Class, fact.Status)
	return nil, f, fact
}

func strictVideoResult(template *mediacontract.Template, job media.JobCall, record *jobs.Record, result *transport.Result) error {
	switch job.(type) {
	case media.VideoGet, media.VideoDelete:
		if !result.Source.Valid() || record.UpstreamJobID == nil {
			return errors.New("native video source is unavailable")
		}
		if _, err := template.JSONResult(template.Descriptor("unary"), result.Source); err != nil {
			return err
		}
		id, _ := result.Source.Root().Lookup("id")
		if actual, _ := id.Text(); actual != *record.UpstreamJobID {
			return errors.New("native video identity changed")
		}
	case media.VideoContent:
		artifact := mediaArtifact(result.Payload)
		if artifact == nil {
			return errors.New("native video content is unavailable")
		}
		_, err := artifact.BlobReference()
		return err
	}
	return nil
}

func (s surface) videoJobBroken(timed events.AttemptFact, result *transport.Result, trace *telemetry.AttemptTrace) (*transport.Result, *kernel.AttemptFailure, events.AttemptFact) {
	if artifact := mediaArtifact(result.Payload); artifact != nil {
		if err := s.spool.Remove(artifact.Handle); err != nil {
			s.kernel.Log.Warn("staged video content cleanup failed", "error", err)
		}
	}
	fact := timed
	fact.Class = kernel.ClassProtocol
	fact.Duration = s.kernel.Entry.Now().Sub(fact.StartedAt)
	fact.RecordEvidence(true)
	trace.Finish(fact.Class, result.Status)
	return nil, kernel.NewAttemptFailure(kernel.AttemptFailureSpec{Class: kernel.ClassProtocol, Status: result.Status, Dispatched: true}), fact
}

func (s surface) videoJobSucceeded(record *jobs.Record, timed events.AttemptFact, result *transport.Result, trace *telemetry.AttemptTrace) (*transport.Result, *kernel.AttemptFailure, events.AttemptFact) {
	fact := timed
	fact.Class = kernel.ClassSuccess
	fact.Status = result.Status
	firstByte := result.FirstByte
	fact.FirstByte = &firstByte
	fact.Usage = mediaUsage(nil, result)
	fact.Committed = true
	fact.RecordEvidence(false)
	s.kernel.Execute.RecordProviderHealth(record.ProviderID, fact, false)
	if u := fact.Usage; u != nil {
		trace.RecordUsage(telemetry.UsageFromWire(u))
	}
	trace.Finish(fact.Class, fact.Status)
	return result, nil, fact
}

func (s surface) jobRefused(fact events.AttemptFact, failure *kernel.AttemptFailure) (*transport.Result, *kernel.AttemptFailure, events.AttemptFact) {
	fact.Class = failure.Class()
	fact.Duration = s.kernel.Entry.Now().Sub(fact.StartedAt)
	fact.RecordEvidence(false)
	return nil, failure, fact
}

type listPollCandidate struct {
	pageIdx    int
	record     jobs.Record
	upstreamID string
}

type listRefreshResult struct {
	ran        bool
	record     jobs.Record
	fact       *events.AttemptFact
	dispatched bool
	cancelled  bool
	err        *fault.Error
}

func shouldPollListRecord(record jobs.Record, now time.Time) (string, bool) {
	if !record.State.Polling() {
		return "", false
	}
	upstreamID, ok := record.Upstream()
	if !ok {
		return "", false
	}
	if record.LastPolledAt != nil && record.LastPolledAt.After(now.Add(-jobs.PollGate)) {
		return "", false
	}
	return upstreamID, true
}

func (s surface) refreshListRecords(ctx context.Context, x *kernel.Run, items []jobs.Record, workers int) ([]jobs.Record, *fault.Error) {
	refreshed := slices.Clone(items)
	if len(items) == 0 {
		return refreshed, nil
	}
	now := s.kernel.Entry.Now()
	candidates := make([]listPollCandidate, 0, len(items))
	var strictSlugs []string
	for i, record := range items {
		upstreamID, ok := shouldPollListRecord(record, now)
		if !ok {
			continue
		}
		candidates = append(candidates, listPollCandidate{pageIdx: i, record: record, upstreamID: upstreamID})
		if record.StrictContract {
			strictSlugs = append(strictSlugs, record.RouteSlug)
		}
	}
	if len(candidates) == 0 {
		return refreshed, nil
	}
	if len(strictSlugs) > 0 {
		routes, err := s.deps.Store.RouteAuthorities(ctx, strictSlugs)
		filtered := candidates[:0]
		for _, c := range candidates {
			if c.record.StrictContract {
				if err != nil {
					continue
				}
				info, ok := routes[c.record.RouteSlug]
				if !ok || pinned.RetainedContract(true, info.Fidelity, pinned.RetainedRetrieval) != nil {
					continue
				}
			}
			filtered = append(filtered, c)
		}
		candidates = filtered
		if len(candidates) == 0 {
			return refreshed, nil
		}
	}
	records := make([]jobs.Record, len(candidates))
	for i, c := range candidates {
		records[i] = c.record
	}
	targets := s.deps.Jobs.Targets(ctx, records)

	results := make([]listRefreshResult, len(candidates))
	waveCtx, cancelWave := context.WithCancel(ctx)
	boundedPool(waveCtx, len(candidates), workers, func(wctx context.Context, i int) {
		c := candidates[i]
		res := s.pollListRecordWithTarget(wctx, ctx, x, c.record, c.upstreamID, targets[i])
		results[i] = res
		if res.err != nil {
			cancelWave()
		}
	})
	cancelWave()

	firstErrIdx, firstCancelIdx := -1, -1
	for i, res := range results {
		if !res.ran {
			continue
		}
		refreshed[candidates[i].pageIdx] = res.record
		x.Accounting.RecordAttempt(res.fact, res.dispatched)
		if res.err != nil {
			if res.cancelled {
				if firstCancelIdx == -1 {
					firstCancelIdx = i
				}
			} else if firstErrIdx == -1 {
				firstErrIdx = i
			}
		}
	}
	if firstErrIdx >= 0 {
		return refreshed, results[firstErrIdx].err
	}
	if firstCancelIdx >= 0 {
		return refreshed, results[firstCancelIdx].err
	}
	return refreshed, nil
}

func (s surface) pollListRecordWithTarget(waveCtx, parentCtx context.Context, x *kernel.Run, record jobs.Record, upstreamID string, target jobs.TargetResult) listRefreshResult {
	result, transportFailure, fact := s.videoJobCallWithTarget(waveCtx, x, &record, media.VideoGet{ID: upstreamID}, target.Resolved, target.Err)
	if transportFailure != nil {
		if transportFailure.Quota() != "" || transportFailure.Class() == kernel.ClassLimitsUnavailable {
			return listRefreshResult{
				ran:       true,
				record:    record,
				fact:      &fact,
				cancelled: parentCtx.Err() == nil && waveCtx.Err() != nil,
				err:       transportFailure.Fault(),
			}
		}
		return listRefreshResult{
			ran:        true,
			record:     record,
			fact:       &fact,
			dispatched: transportFailure.Dispatched(),
		}
	}
	update, ok := jobs.Observe(mediaVideo(result), s.kernel.Entry.Now())
	if !ok {
		return listRefreshResult{ran: true, record: record, fact: &fact, dispatched: true}
	}
	updated, err := s.deps.Store.Refresh(parentCtx, record.ID, jobs.Unfenced, update)
	if err != nil {
		return listRefreshResult{ran: true, record: record, fact: &fact, dispatched: true}
	}
	return listRefreshResult{ran: true, record: updated, fact: &fact, dispatched: true}
}
