package pinned

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

const DefaultBatchCompletionWindow = 24 * time.Hour

type BatchIntent struct {
	ResourceID uuid.UUID
	Kind       string
	Adapter    connectors.BatchAdapter
	Surface    batches.Surface
	Operation  wire.LineOperation
	Window     time.Duration
	Expected   *int64
	Submission batches.Submission
	Source     oif.Document
	Body       []byte
	Effective  []byte
	Serving    oif.ServingIdentity
}

type batchSubmission struct {
	Resource resources.Resource
	expected *int64
}

type AcceptedBatch struct {
	UpstreamID string
	State      string
	Metadata   json.RawMessage
	Expected   *int64
	Contract   []byte
}

func (s *Service) BeginBatch(ctx context.Context, x *kernel.Call, authorityID string, p *kernel.Pin, intent BatchIntent) (batchSubmission, *fault.Error) {
	if s.batches == nil {
		return batchSubmission{}, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Batch settlement is not configured.")
	}
	if p.Provider.CredentialSource == "caller" {
		return batchSubmission{}, kernel.PolicyUnavailable("target_capability", "Batch submissions require gateway-managed credentials so settlement can run after the request ends.")
	}
	digester := s.digester
	if digester == nil {
		return batchSubmission{}, fault.ServerError(http.StatusServiceUnavailable, "authority_unavailable", "Batch submission identity is unavailable.")
	}
	now := s.kernel.Now()
	template, err := s.SettlementTemplate(x, p, string(intent.Surface), string(intent.Operation), now)
	if err != nil {
		return batchSubmission{}, fault.ServerError(http.StatusServiceUnavailable, "accounting_unavailable", "Batch usage accounting could not be prepared.")
	}
	normalized, err := httpwire.NormalizeJSON(intent.Body)
	if err != nil {
		return batchSubmission{}, fault.InvalidRequest("invalid_json", "The batch submission must be valid JSON.", nil)
	}
	identity, err := json.Marshal([]string{authorityID, x.Route.Slug, string(intent.Surface), intent.Kind, string(intent.Operation), string(normalized)})
	if err != nil {
		return batchSubmission{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "Batch submission identity could not be encoded.")
	}
	resource := s.batchResource(x, authorityID, p, intent)
	err = s.batches.BeginSubmission(ctx, batches.Intent{
		ResourceID: resource.UUID, Adapter: intent.Adapter, Binding: batchBinding(resource), Surface: intent.Surface,
		SubmissionDigest: digester.Digest(secrets.BatchSubmissionDigest, string(identity)), LineOperation: intent.Operation,
		Template: template, ExpectedResults: intent.Expected, Submission: intent.Submission,
		CreatorDeadline: creatorDeadline(ctx, now, x.Route.OverallTimeout), CloseAfter: now.Add(intent.Window + 48*time.Hour),
	})
	if errors.Is(err, batches.ErrSubmissionInFlight) {
		return batchSubmission{}, fault.ServerError(http.StatusConflict, "submission_unknown",
			"An identical batch submission has an unknown outcome; list batches before retrying.")
	}
	if err != nil {
		return batchSubmission{}, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Batch submission intent could not be stored.")
	}
	submission := batchSubmission{Resource: resource, expected: intent.Expected}
	if intent.Kind != resources.KindStrictBatch {
		return submission, nil
	}
	payload, err := json.Marshal(kernel.DurableDocument{
		Version: *resource.ContractVersion, Source: intent.Source.Bytes(), Effective: intent.Effective,
		Binding: p.Model, Serving: intent.Serving,
	})
	if err != nil {
		s.abandonBatch(ctx, resource.UUID)
		return batchSubmission{}, DurableError(err)
	}
	if err = s.contracts.StageDurableContract(ctx, resource.UUID, payload, resource.ExpiresAt); err != nil {
		s.abandonBatch(ctx, resource.UUID)
		return batchSubmission{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "The native batch contract could not be staged.")
	}
	return submission, nil
}

func (s *Service) batchResource(x *kernel.Call, authorityID string, p *kernel.Pin, intent BatchIntent) resources.Resource {
	id := intent.ResourceID
	if id == uuid.Nil {
		id = uuid.Must(uuid.NewV7())
	}
	resource := resources.Resource{
		UUID: id, Kind: intent.Kind, APIKeyID: authorityID, RouteSlug: x.Route.Slug,
		ProviderID: p.Provider.ID, ProviderRevisionID: p.Provider.RevisionID,
		RouteRevisionID: x.Route.RevisionID, TargetID: p.Target.ID, SlotID: p.Slot.ID,
		CredentialID: p.Slot.CredentialID, Metadata: json.RawMessage(`{}`),
	}
	if intent.Kind != resources.KindStrictBatch {
		return resource
	}
	version := resources.DurableContractVersion
	resource.ContractVersion, resource.ExpiresAt, resource.Metadata = &version, s.DurableExpiry(nil), DurableMetadata(p.Model)
	return resource
}

func batchBinding(resource resources.Resource) batches.Binding {
	return batches.Binding{
		Kind: resource.Kind, APIKeyID: resource.APIKeyID, RouteSlug: resource.RouteSlug,
		RouteRevisionID: resource.RouteRevisionID, ProviderID: resource.ProviderID,
		ProviderRevisionID: resource.ProviderRevisionID, TargetID: resource.TargetID,
		SlotID: resource.SlotID, CredentialID: resource.CredentialID,
	}
}

func creatorDeadline(ctx context.Context, now time.Time, overallTimeoutMillis int64) time.Time {
	deadline := now.Add(time.Duration(overallTimeoutMillis) * time.Millisecond)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		return ctxDeadline.Add(kernel.ResourceCommitTimeout)
	}
	return deadline.Add(kernel.ResourceCommitTimeout)
}

func (s *Service) abandonBatch(ctx context.Context, resourceID uuid.UUID) {
	commitCtx, stop := kernel.ResourceCommitContext(ctx)
	defer stop()
	if err := s.batches.DeleteSubmission(commitCtx, resourceID); err != nil {
		s.kernel.Log.Warn("batch submission intent could not be removed", "resource_id", resourceID, "error", err)
	}
}

func (s *Service) SendBatch(ctx context.Context, x *kernel.Call, p *kernel.Pin, resourceID uuid.UUID, endpoint string, body []byte) ([]byte, *kernel.PinnedExchange, *fault.Error) {
	resp, failure := s.kernel.PinnedDo(ctx, x, p, http.MethodPost, endpoint, body, "application/json")
	if failure != nil {
		if failure.Acceptance.Unresolved() {
			return nil, nil, s.BatchSubmissionUnknown(ctx, resourceID, "The provider may have accepted this batch, but its outcome is unknown.")
		}
		s.abandonBatch(ctx, resourceID)
		return nil, nil, kernel.UpstreamError(failure)
	}
	defer func() { _ = resp.Body.Close() }()

	result, err := resp.ReadBody(s.kernel.Config.MaxResponseBytes)
	if err != nil {
		return nil, nil, s.BatchSubmissionUnknown(ctx, resourceID, "The provider response could not be read. The batch may have been accepted.")
	}
	return result, resp.Exchange, nil
}

func (s *Service) ActivateBatch(ctx context.Context, submission batchSubmission, accepted AcceptedBatch) (*resources.Resource, *fault.Error) {
	commitCtx, stop := kernel.ResourceCommitContext(ctx)
	defer stop()
	stored, err := s.commitAcceptedBatch(commitCtx, submission, accepted)
	if err == nil {
		return stored, nil
	}
	if markErr := s.batches.MarkUnknown(commitCtx, submission.Resource.UUID, batches.ErrorSubmissionCommitUnavailable, s.kernel.Now()); markErr != nil {
		s.kernel.Log.Warn("accepted batch intent could not be marked unknown", "resource_id", submission.Resource.UUID, "error", markErr)
	}
	return nil, fault.ServerError(http.StatusBadGateway, "submission_unknown", "The provider accepted the batch, but its local state could not be confirmed.")
}

func (s *Service) commitAcceptedBatch(ctx context.Context, submission batchSubmission, accepted AcceptedBatch) (*resources.Resource, error) {
	resource := submission.Resource
	resource.UpstreamID, resource.State = accepted.UpstreamID, accepted.State
	if accepted.Metadata != nil {
		resource.Metadata = accepted.Metadata
	}
	expected := submission.expected
	if expected == nil {
		expected = accepted.Expected
	}
	return s.batches.ActivateResource(ctx, s.store, s.contracts, &resource, accepted.Contract, expected)
}

func (s *Service) RequireBatchEvidenceSettled(ctx context.Context, resourceID uuid.UUID) *fault.Error {
	if s.batches == nil {
		return fault.ServerError(http.StatusServiceUnavailable, "accounting_unavailable", "Batch settlement state is unavailable.")
	}
	pending, err := s.batches.Pending(ctx, resourceID)
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "accounting_unavailable", "Batch settlement state could not be read.")
	}
	if pending {
		return fault.ServerError(http.StatusConflict, "batch_settlement_pending", "The resource is still needed for batch settlement; retry after settlement closes.")
	}
	return nil
}

func (s *Service) BatchSubmissionUnknown(ctx context.Context, resourceID uuid.UUID, message string) *fault.Error {
	return s.MarkBatchUnknown(ctx, resourceID, fault.ServerError(http.StatusBadGateway, "submission_unknown", message))
}

func (s *Service) MarkBatchUnknown(ctx context.Context, resourceID uuid.UUID, failure *fault.Error) *fault.Error {
	commitCtx, stop := kernel.ResourceCommitContext(ctx)
	defer stop()
	if err := s.batches.MarkUnknown(commitCtx, resourceID, batches.ErrorSubmissionUnknown, s.kernel.Now()); err != nil {
		s.kernel.Log.Warn("batch submission outcome could not be recorded", "resource_id", resourceID, "error", err)
	}
	return failure
}

func (s *Service) SettlementTemplate(x *kernel.Call, p *kernel.Pin, surface, lineOperation string, now time.Time) (*usage.Event, error) {
	event, fact, err := s.kernel.SettlementEvent(x, p, surface, lineOperation, now)
	if err != nil {
		return nil, err
	}
	if p.Provider.ProfileID == connectors.BedrockBatchProfile {
		uncertain := aggregateTariffNeedsPerRecordUsage(fact.Price) ||
			aggregateTariffNeedsPerRecordUsage(fact.CardRev.Explicit(string(p.Provider.Kind), p.Provider.VendorID, p.Model, lineOperation))
		policy, err := withPolicyFlag(*event.Attempts[0].Routing.Policy, "batch_aggregate_pricing_uncertain", uncertain)
		if err != nil {
			return nil, err
		}
		event.Attempts[0].Routing.Policy = &policy
	}
	if _, err := usage.Validate(event); err != nil {
		return nil, err
	}
	return event, nil
}

// A manifest supplies only aggregate text-token totals. Per-invocation fees,
// tiers and specialized meters cannot be reconstructed from those totals.
func aggregateTariffNeedsPerRecordUsage(price *rates.RoutingPrice) bool {
	if price == nil {
		return false
	}
	if len(price.Tiers) > 0 || len(price.ToolCalls) > 0 {
		return true
	}
	if price.PerRequest != nil && strings.Trim(*price.PerRequest, "0.") != "" {
		return true
	}
	for _, rate := range []*string{
		price.UnitPrice, price.CachedInputPerMillion,
		price.CacheWriteInputPerMillion, price.CacheWrite5MInputPerMillion, price.CacheWrite1HInputPerMillion,
		price.AudioInputPerMillion, price.CachedAudioInputPerMillion, price.AudioOutputPerMillion,
		price.ImageInputPerMillion, price.CachedImageInputPerMillion, price.ImageOutputPerMillion,
	} {
		if rate != nil {
			return true
		}
	}
	return false
}

func withPolicyFlag(policy json.RawMessage, name string, value bool) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(policy, &fields); err != nil {
		return nil, err
	}
	fields[name] = json.RawMessage(strconv.FormatBool(value))
	return json.Marshal(fields)
}
