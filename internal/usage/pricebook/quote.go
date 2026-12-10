package pricebook

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/usage"
)

func Quote(ctx context.Context, tx pgx.Tx, event *usage.Event, u usage.AttemptUsage, startedAt time.Time,
	successful bool, providerID, model, project string) (AttemptPricing, error) {
	return priceUsageQuoted(ctx, tx, event, u, startedAt, successful, providerID, model, routingPin{}, quoteConsumer{set: true, project: project})
}
