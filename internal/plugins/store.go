package plugins

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/platform/database"
)

func pinnedDigests(ctx context.Context, q database.Queryer, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT pl.digest FROM olp.plugins pl
		WHERE pl.approved_at IS NOT NULL AND (
			EXISTS (
				SELECT 1 FROM olp.providers p LEFT JOIN olp.provider_revisions r ON r.id=p.active_revision_id
				WHERE p.kind='plugin' AND p.configuration->>'profile_revision'=pl.digest
				   OR r.configuration->>'kind'='plugin' AND r.configuration->>'profile_revision'=pl.digest
			)
			OR EXISTS (
				SELECT 1 FROM olp.guardrails g JOIN olp.guardrail_revisions r ON r.id=g.active_revision_id
				WHERE g.type='plugin' AND r.configuration->>'plugin_version'=pl.digest
			)
			OR EXISTS (
				SELECT 1 FROM olp.route_revisions r, jsonb_array_elements(r.behavior->'selectors') s
				WHERE s #>> '{when,plugin,digest}'=pl.digest
			)
		)
		ORDER BY pl.approved_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type GuardrailBuild struct {
	Name      string
	Approved  bool
	Guardrail bool
}

func FindGuardrailBuild(ctx context.Context, q database.Queryer, digest string) (*GuardrailBuild, error) {
	var b GuardrailBuild
	err := q.QueryRow(ctx, "SELECT manifest->>'name', approved_at IS NOT NULL, COALESCE((manifest->'capabilities'->>'guardrail')::boolean, false) FROM olp.plugins WHERE digest=$1", digest).
		Scan(&b.Name, &b.Approved, &b.Guardrail)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}
