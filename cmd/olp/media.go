package main

import (
	"context"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	connectortransport "github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/release"
)

type mediaPlane struct {
	spool     *staging.Spool
	transport *transport.Transport
	service   *jobs.Service
}

func newMediaPlane(c Config, pool *pgxpool.Pool, policy *egress.Policy, credentials release.Credentials, gaps *atomic.Uint64, life *lifecycle, log *slog.Logger) (mediaPlane, error) {
	spool, err := staging.NewSpool(c.Media.spoolDirectory(), c.Media.SpoolCapacityBytes, log)
	if err != nil {
		return mediaPlane{}, err
	}
	life.addResource("media spool", func(context.Context) error { return spool.Close() })
	mediaTransport := transport.New(transport.Deps{
		Client:           policy.Client(kernel.UpstreamHeaderTimeout),
		Auth:             connectortransport.NewAuth(policy, os.Getenv),
		Egress:           policy,
		Spool:            spool,
		MaxResponseBytes: c.Egress.MaxResponseBytes,
		Log:              log,
	})
	return mediaPlane{
		spool:     spool,
		transport: mediaTransport,
		service: jobs.New(jobs.Deps{
			Store:       jobs.NewStore(pool),
			Transport:   mediaTransport,
			Credentials: credentials,
			Gaps:        gaps,
			Log:         log,
			Now:         time.Now,
		}),
	}, nil
}
