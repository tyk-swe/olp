package pinned

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/routing"
)

type Binding struct {
	Target   routing.Target
	Provider routing.Provider
	Attempt  routing.Attempt
	Slot     routing.Slot
	Model    string
}

type Digester interface {
	Digest(secrets.DigestPurpose, string) []byte
}

type Stores struct {
	Lifecycle *resources.LifecycleStore
	Retained  *resources.RetainedStore
	Gemini    *resources.GeminiStore
	Staging   *staging.Spool
	Resources *resources.Store
	Contracts *resources.ContractStore
	Batches   *batches.Store
	Resolver  *resources.Resolver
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

func New(stores Stores, digester Digester, log *slog.Logger, now func() time.Time, maxResponseBytes int64) *Service {
	return &Service{store: stores.Resources, contracts: stores.Contracts, batches: stores.Batches, resolver: stores.Resolver,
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
