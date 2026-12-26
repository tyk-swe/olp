package pinned

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/routing"
)

type Binding struct {
	Target      routing.Target
	Provider    routing.Provider
	Attempt     routing.Attempt
	Slot        routing.Slot
	Model       string
	PublicModel string
}

type Digester interface {
	Digest(secrets.DigestPurpose, string) []byte
}

type Service struct {
	store            *resources.Store
	contracts        *resources.ContractStore
	batches          *batches.Store
	resolver         *resources.Resolver
	digester         Digester
	log              *slog.Logger
	now              func() time.Time
	maxResponseBytes int64
}

func New(store *resources.Store, contracts *resources.ContractStore, batchStore *batches.Store, resolver *resources.Resolver,
	digester Digester, log *slog.Logger, now func() time.Time, maxResponseBytes int64) *Service {
	return &Service{store: store, contracts: contracts, batches: batchStore, resolver: resolver,
		digester: digester, log: log, now: now, maxResponseBytes: maxResponseBytes}
}

func PinUnavailable() *fault.Error {
	return fault.ServerError(http.StatusConflict, "provider_resource_credential_unavailable",
		"The provider revision, slot, or credential that owns this object is no longer available.")
}

func RetainedFileOperation(r *resources.Resource) string {
	var meta struct {
		Operation string `json:"file_operation"`
	}
	if r != nil && json.Unmarshal(r.Metadata, &meta) == nil && slices.Contains([]string{"fine_tuning", "vector_store", "eval", "generation"}, meta.Operation) {
		return meta.Operation
	}
	return "batch"
}
