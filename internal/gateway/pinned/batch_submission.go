package pinned

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
)

const DefaultBatchCompletionWindow = 24 * time.Hour

type BatchIntent struct {
	ResourceID          uuid.UUID
	Kind                string
	Adapter             connectors.BatchAdapter
	Surface             batches.Surface
	Operation           wire.LineOperation
	Window              time.Duration
	Expected            *int64
	Submission          batches.Submission
	Source              oif.Document
	Body                []byte
	Effective           []byte
	Serving             oif.ServingIdentity
	ParentResourceID    *uuid.UUID
	RetryIdempotencyKey string
	GuardrailSummary    json.RawMessage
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

func (s *Service) BeginBatch(ctx context.Context, x BatchAccount, intent BatchIntent) (batchSubmission, *fault.Error) {
	if s.batches == nil {
		return batchSubmission{}, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Batch settlement is not configured.")
	}
	p := x.Binding
	if p.Provider.CredentialSource == "caller" {
		return batchSubmission{}, fault.PolicyUnavailable("target_capability", "Batch submissions require gateway-managed credentials so settlement can run after the request ends.")
	}
	digester := s.digester
	if digester == nil {
		return batchSubmission{}, fault.ServerError(http.StatusServiceUnavailable, "authority_unavailable", "Batch submission identity is unavailable.")
	}
	now := x.Envelope.StartedAt
	template, err := x.SettlementTemplate(string(intent.Surface), string(intent.Operation))
	if err != nil {
		return batchSubmission{}, fault.ServerError(http.StatusServiceUnavailable, "accounting_unavailable", "Batch usage accounting could not be prepared.")
	}
	normalized, err := httpwire.NormalizeJSON(intent.Body)
	if err != nil {
		return batchSubmission{}, fault.InvalidRequest("invalid_json", "The batch submission must be valid JSON.", nil)
	}
	identity, err := json.Marshal([]string{x.Envelope.KeyID, x.Route.Slug, string(intent.Surface), intent.Kind, string(intent.Operation), string(normalized)})
	if err != nil {
		return batchSubmission{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "Batch submission identity could not be encoded.")
	}
	resource := s.batchResource(x, intent)
	err = s.batches.BeginSubmission(ctx, batches.Intent{
		ResourceID: resource.UUID, Adapter: intent.Adapter, Binding: batchBinding(resource), Surface: intent.Surface,
		SubmissionDigest: digester.Digest(secrets.BatchSubmissionDigest, string(identity)), LineOperation: intent.Operation,
		Template: template, ExpectedResults: intent.Expected, Submission: intent.Submission,
		CreatorDeadline: creatorDeadline(ctx, now, x.Route.OverallTimeout), CloseAfter: now.Add(intent.Window + 48*time.Hour),
		ParentResourceID: intent.ParentResourceID, RetryIdempotencyKey: intent.RetryIdempotencyKey, GuardrailSummary: intent.GuardrailSummary,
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
	payload, err := json.Marshal(refs.DurableDocument{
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

func (s *Service) batchResource(x BatchAccount, intent BatchIntent) resources.Resource {
	p := x.Binding
	id := intent.ResourceID
	if id == uuid.Nil {
		id = uuid.Must(uuid.NewV7())
	}
	resource := resources.Resource{
		UUID: id, Kind: intent.Kind, APIKeyID: x.Envelope.KeyID, RouteSlug: x.Route.Slug,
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
		return ctxDeadline.Add(refs.CommitTimeout)
	}
	return deadline.Add(refs.CommitTimeout)
}

func (s *Service) abandonBatch(ctx context.Context, resourceID uuid.UUID) {
	commitCtx, stop := refs.CommitContext(ctx)
	defer stop()
	if err := s.batches.DeleteSubmission(commitCtx, resourceID); err != nil {
		s.log.Warn("batch submission intent could not be removed", "resource_id", resourceID, "error", err)
	}
}

func (s *Service) RejectBatch(ctx context.Context, resourceID uuid.UUID, acceptance upstream.Acceptance, refusal *fault.Error) *fault.Error {
	if acceptance.Unresolved() {
		return s.BatchSubmissionUnknown(ctx, resourceID, "The provider may have accepted this batch, but its outcome is unknown.")
	}
	s.abandonBatch(ctx, resourceID)
	return refusal
}

func (s *Service) ActivateBatch(ctx context.Context, submission batchSubmission, accepted AcceptedBatch) (*resources.Resource, *fault.Error) {
	commitCtx, stop := refs.CommitContext(ctx)
	defer stop()
	stored, err := s.commitAcceptedBatch(commitCtx, submission, accepted)
	if err == nil {
		return stored, nil
	}
	if markErr := s.batches.MarkUnknown(commitCtx, submission.Resource.UUID, batches.ErrorSubmissionCommitUnavailable, s.now()); markErr != nil {
		s.log.Warn("accepted batch intent could not be marked unknown", "resource_id", submission.Resource.UUID, "error", markErr)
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
	commitCtx, stop := refs.CommitContext(ctx)
	defer stop()
	if err := s.batches.MarkUnknown(commitCtx, resourceID, batches.ErrorSubmissionUnknown, s.now()); err != nil {
		s.log.Warn("batch submission outcome could not be recorded", "resource_id", resourceID, "error", err)
	}
	return failure
}
