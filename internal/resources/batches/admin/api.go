package admin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

const operatorBatchTimeout = 5 * time.Minute

type API struct {
	Access      *access.Server
	Resolver    *resources.Resolver
	Credentials release.Credentials
	Egress      *egress.Policy
	Connections *egress.ConnectionClientCache
	Client      *http.Client
	Readers     upstream.Readers
	Release     func() *release.Release
	Log         *slog.Logger
}

func (a *API) Register(mux *http.ServeMux) {
	a.Access.Route(mux, "GET /api/v1/batch-jobs", a.list)
	a.Access.Route(mux, "GET /api/v1/batch-jobs/{job_id}", a.get)
	a.Access.Route(mux, "POST /api/v1/batch-jobs/{job_id}/refresh", a.refresh, access.MaxBody(1024), access.Deadline(operatorBatchTimeout))
	a.Access.Route(mux, "POST /api/v1/batch-jobs/{job_id}/cancel", a.cancel, access.MaxBody(1024), access.Deadline(operatorBatchTimeout))
	a.Access.Route(mux, "GET /api/v1/batch-jobs/{job_id}/preview", a.preview, access.MaxBody(1024), access.Deadline(operatorBatchTimeout))
	a.Access.Stream(mux, "GET /api/v1/batch-jobs/{job_id}/content", a.content, access.MaxBody(1024), access.Deadline(operatorBatchTimeout))
	a.Access.Route(mux, "POST /api/v1/batch-jobs/{job_id}/retry", a.retry, access.MaxBody(1024), access.Deadline(operatorBatchTimeout))
}

var (
	errBatchNotFound = problem.Fail(http.StatusNotFound, "not_found", "The batch job does not exist.")
)

func (a *API) logger() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (a *API) guardrailEngine(routeSlug, apiKeyID string) *guardrails.Engine {
	if a.Release == nil {
		return nil
	}
	rel := a.Release()
	if rel == nil {
		return nil
	}
	view := rel.Snapshot()
	if view == nil {
		return nil
	}
	return view.GuardrailEngine(routeSlug, apiKeyID)
}

func (a *API) resolveTarget(ctx context.Context, record batchJobRecord) (upstream.Target, error) {
	if a.Resolver == nil || a.Credentials == nil || a.Egress == nil {
		return upstream.Target{}, problem.Fail(http.StatusServiceUnavailable, "provider_unavailable", "Batch provider runtime is unavailable.")
	}
	var credID *string
	if record.credentialID != nil {
		s := record.credentialID.String()
		credID = &s
	}
	res := resources.Resource{
		UUID:               record.id,
		Kind:               record.kind,
		APIKeyID:           record.apiKeyID.String(),
		RouteSlug:          record.route,
		RouteRevisionID:    record.routeRevisionID.String(),
		ProviderID:         record.providerID.String(),
		ProviderRevisionID: record.providerRevisionID.String(),
		TargetID:           record.targetID,
		SlotID:             record.slotID.String(),
		CredentialID:       credID,
		UpstreamID:         record.upstreamID,
	}
	res.Metadata, _ = json.Marshal(map[string]string{"upstream_model": record.upstreamModel})
	pin, err := a.Resolver.ResolveCurrent(ctx, &res, "batch")
	if errors.Is(err, resources.ErrUnavailable) {
		return upstream.Target{}, problem.Fail(http.StatusConflict, "provider_credential_unavailable", "The batch job's provider credential is no longer available.")
	}
	if err != nil {
		return upstream.Target{}, problem.Fail(http.StatusServiceUnavailable, "provider_unavailable", "The batch job's provider target could not be resolved.")
	}
	provider, slot := pin.Invocation.Provider, pin.Invocation.Slot
	config := provider.Connector()
	if config.CredentialSource == "caller" {
		return upstream.Target{}, problem.Fail(http.StatusConflict, "batch_caller_credential", "This batch job runs on the caller's credential and cannot be accessed from the management API.")
	}
	if slot.CredentialID == nil && connectors.SecretRequired(config.AuthMode) || slot.CredentialID != nil && a.Credentials.Eligibility(*slot.CredentialID) != routing.Eligible {
		return upstream.Target{}, problem.Fail(http.StatusConflict, "provider_credential_unavailable", "The batch job's provider credential is not eligible.")
	}
	resolver := invoke.Resolver{
		Credentials:   a.Credentials,
		Policy:        a.Egress,
		Connections:   a.Connections,
		DefaultClient: a.Client,
		HeaderTimeout: operatorBatchTimeout,
	}
	target, err := resolver.Bind(nil, pin.Invocation, nil).Resolve(ctx)
	if err != nil {
		return upstream.Target{}, problem.Fail(http.StatusServiceUnavailable, "provider_unavailable", "The batch job's upstream connection could not be established.")
	}
	return upstream.Target{
		Config: config,
		Model:  pin.Invocation.Model,
		Secret: target.Credential.Secret,
		Client: target.Client,
	}, nil
}

func (a *API) auditEvent(action string, record batchJobRecord) access.Event {
	var project *string
	if record.projectID != nil {
		s := record.projectID.String()
		project = &s
	}
	return access.Event{
		Action:   action,
		Resource: "batch_job",
		ID:       record.id.String(),
		Project:  project,
	}
}

func checkJobProjectScope(record batchJobRecord, p authz.Principal, need authz.Need) error {
	var project *string
	if record.projectID != nil {
		s := record.projectID.String()
		project = &s
	}
	return p.Project(project, need)
}

func toSettlement(record batchJobRecord) batches.Settlement {
	var credID *string
	if record.credentialID != nil {
		s := record.credentialID.String()
		credID = &s
	}
	var submission batches.Submission
	if record.inputFileID != nil || record.endpoint != "" {
		submission = batches.FilesSubmission{
			InputFileID:      derefString(record.inputFileID),
			LocalInputFileID: record.localInputFileID,
			Endpoint:         record.endpoint,
			CompletionWindow: record.completionWindow,
		}
	}
	return batches.Settlement{
		Intent: batches.Intent{
			ResourceID:      record.id,
			Adapter:         connectors.BatchAdapter(record.adapter),
			Surface:         batches.Surface(record.surface),
			ExpectedResults: record.expectedResults,
			Submission:      submission,
			Binding: batches.Binding{
				Kind:               record.kind,
				APIKeyID:           record.apiKeyID.String(),
				RouteSlug:          record.route,
				RouteRevisionID:    record.routeRevisionID.String(),
				ProviderID:         record.providerID.String(),
				ProviderRevisionID: record.providerRevisionID.String(),
				TargetID:           record.targetID,
				SlotID:             record.slotID.String(),
				CredentialID:       credID,
			},
		},
		UpstreamID: record.upstreamID,
		State:      batches.State(record.settlementState),
		CreatedAt:  record.createdAt,
	}
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func parseJobID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("job_id"))
	if err != nil {
		return uuid.Nil, errBatchNotFound
	}
	return id, nil
}
