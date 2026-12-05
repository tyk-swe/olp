package observability

import (
	"context"
	"errors"
	"fmt"

	"github.com/tyk-swe/olp/internal/platform/database"
)

// epochHealth is the gateway-epoch completeness picture readiness reports.
type epochHealth struct {
	OpenEpochs                int64
	UnresolvedEpochs          int64
	HistoricalUncertainGaps   int64
	UnresolvedEventLowerBound int64
}

// ReadepochHealth summarizes gateway epochs and retained uncertainty gaps.
func readEpochHealth(ctx context.Context, q database.Queryer) (epochHealth, error) {
	var health epochHealth
	err := q.QueryRow(ctx, `SELECT COUNT(*) FILTER (WHERE gracefully_closed_at IS NULL
				AND stale_detected_at IS NULL)::bigint,
			COUNT(*) FILTER (WHERE stale_detected_at IS NOT NULL
				AND acknowledged_at IS NULL)::bigint,
			COALESCE(sum(GREATEST(accepted - persisted - abandoned, 0))
				FILTER (WHERE stale_detected_at IS NOT NULL
					AND acknowledged_at IS NULL), 0)::bigint,
			((SELECT COUNT(*) FROM olp.request_metadata_ingestion_gaps
				WHERE certainty = 'lower_bound')
				+ (SELECT COALESCE(sum(uncertain_gap_count), 0) FROM olp.request_metadata_gap_hourly))::bigint
		FROM olp.request_metadata_gateway_epochs`).Scan(
		&health.OpenEpochs, &health.UnresolvedEpochs, &health.UnresolvedEventLowerBound, &health.HistoricalUncertainGaps)
	if err != nil {
		return epochHealth{}, fmt.Errorf("read gateway epoch health: %w", err)
	}
	if health.UnresolvedEventLowerBound < 0 || health.HistoricalUncertainGaps < 0 {
		return epochHealth{}, errors.New("stored request metadata gap count is invalid")
	}
	return health, nil
}
