package admin

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type ruleSilence struct {
	start, end *time.Time
}

func parseSilence(ctx context.Context, tx pgx.Tx, target ruleTarget, raw json.RawMessage) (ruleSilence, error) {
	if raw == nil {
		return ruleSilence{}, nil
	}
	if target.event != contract.NotificationEventRouteLatency || target.projectID == nil {
		return ruleSilence{}, problem.Invalid("silence", "Only project-scoped route latency webhook rules support silences.")
	}
	if string(raw) == "null" {
		return ruleSilence{}, nil
	}
	var input struct {
		StartsAt time.Time `json:"starts_at"`
		EndsAt   time.Time `json:"ends_at"`
	}
	if err := oif.DecodeStrict(raw, &input); err != nil || input.StartsAt.IsZero() || input.EndsAt.IsZero() {
		return ruleSilence{}, problem.Invalid("silence", "Send both start and end as RFC 3339 timestamps.")
	}
	start, end := input.StartsAt.UTC().Truncate(time.Microsecond), input.EndsAt.UTC().Truncate(time.Microsecond)
	var channel contract.NotificationDestinationType
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT type, now() FROM olp.notification_destinations WHERE id=$1", target.destinationID).Scan(&channel, &now); err != nil {
		return ruleSilence{}, err
	}
	if channel != contract.NotificationDestinationTypeWebhook {
		return ruleSilence{}, problem.Invalid("silence", "Only webhook destinations support silences.")
	}
	if !end.After(start) || !end.After(now) || start.Year() < 1 || end.Year() > 9999 {
		return ruleSilence{}, problem.Invalid("silence", "End must be after the start and in the future.")
	}
	return ruleSilence{start: &start, end: &end}, nil
}
