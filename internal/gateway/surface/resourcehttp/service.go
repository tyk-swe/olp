package resourcehttp

import (
	"log/slog"

	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

type Dependencies struct {
	Entry    *kernel.Admission
	Settle   *kernel.Settlement
	Retained *kernel.Retained
	Log      *slog.Logger
}

type Service struct {
	*pinned.Service
	kernel  Dependencies
	spool   *staging.Spool
	uploads *staging.Admission
}

func New(k Dependencies, spool *staging.Spool, uploads *staging.Admission) *Service {
	return &Service{Service: k.Retained.Pins, kernel: k, spool: spool, uploads: uploads}
}
