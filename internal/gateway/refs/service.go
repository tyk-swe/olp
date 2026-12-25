package refs

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage"
)

type Service struct {
	store                           *resources.Store
	contracts                       *resources.ContractStore
	retained                        *resources.RetainedStore
	admission                       *quota.Admission
	now                             func() time.Time
	log                             *slog.Logger
	maxResponseBytes, maxEventBytes int64
	getManyFn                       func(context.Context, string, []resources.LocalLookup) ([]*resources.Resource, []error, error)
	readDurableBatchFn              func(context.Context, string, string, []string) (map[string]DurableRead, error)
}

func New(store *resources.Store, contracts *resources.ContractStore, retained *resources.RetainedStore, admission *quota.Admission, now func() time.Time, log *slog.Logger, maxResponseBytes, maxEventBytes int64) *Service {
	return &Service{store: store, contracts: contracts, retained: retained, admission: admission, now: now, log: log, maxResponseBytes: maxResponseBytes, maxEventBytes: maxEventBytes}
}

func (s *Service) ObserveStoredResponseUsage(ctx context.Context, localID, status string, observed *wire.Usage, complete bool) *fault.Error {
	evidence := usage.AttemptUsage{Evidence: usage.EvidenceUnobservedUncertain}
	if observed != nil {
		evidence = usage.ObservedAttemptUsage(observed, complete, "generation")
	}
	result, err := s.retained.ObserveResponseUsage(ctx, localID, status, evidence, s.now())
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "response_usage_unavailable", "The stored response usage could not be reconciled; retry the request.")
	}
	if err := s.admission.InstallSnapshots(ctx, result.CostSnapshots); err != nil {
		s.log.Warn("response cost snapshot application failed; reconciliation will repair it", "error", err)
	}
	return nil
}
