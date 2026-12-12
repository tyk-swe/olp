package resourcehttp

import (
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

type Service struct {
	*pinned.Service
	kernel  *kernel.Server
	spool   *staging.Spool
	uploads *staging.Admission
}

func New(k *kernel.Server, spool *staging.Spool, uploads *staging.Admission) *Service {
	return &Service{Service: k.Pins, kernel: k, spool: spool, uploads: uploads}
}
