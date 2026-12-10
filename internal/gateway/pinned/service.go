package pinned

import (
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
)

type Service struct {
	kernel    *kernel.Server
	store     *resources.Store
	contracts *resources.ContractStore
	batches   *batches.Store
	resolver  *resources.Resolver
	digester  kernel.Digester
	spool     *staging.Spool
	uploads   *staging.Admission
}

func New(k *kernel.Server, deps kernel.Dependencies) *Service {
	return &Service{
		kernel: k, store: deps.Resources, contracts: deps.Contracts, batches: deps.Batches,
		resolver: deps.Resolver, digester: deps.Digester, spool: deps.Staging, uploads: deps.Uploads,
	}
}
