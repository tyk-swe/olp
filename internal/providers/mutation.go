package providers

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func readTx[T any](ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return fn(tx)
}

func providerMutation(a *access.Server, r *http.Request, plan func(string) access.WritePlan, action string, input any, fn func(ctx context.Context, tx pgx.Tx, p authz.Principal, current *record) (httpkit.Reply, error)) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a, r, plan(id), input, changeable(r.Context(), id), func(tx pgx.Tx, p authz.Principal, current *record) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply, err := fn(r.Context(), tx, p, current)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return reply, access.Event{Action: action, Resource: "provider", ID: id}, nil
	})
}

// A stored replay discloses the provider, so the project check also guards
// replays.
func changeable(ctx context.Context, id string) func(pgx.Tx, authz.Principal) (*record, error) {
	return func(tx pgx.Tx, p authz.Principal) (*record, error) {
		current, err := lockProvider(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if err := p.Project(current.ProjectID, authz.Change); err != nil {
			return nil, err
		}
		return current, nil
	}
}

// unchangedSince locks a provider that a probe read without the lock and
// refuses to store the outcome once the provider has moved on.
func unchangedSince(ctx context.Context, read *record, during string) func(pgx.Tx, authz.Principal) (*record, error) {
	lock := changeable(ctx, read.ID)
	return func(tx pgx.Tx, p authz.Principal) (*record, error) {
		current, err := lock(tx, p)
		if err != nil {
			return nil, err
		}
		if current.ETag != read.ETag {
			return nil, problem.Fail(412, "etag_mismatch", "The connection changed during "+during+"; reload and retry.")
		}
		return current, nil
	}
}

func providerPlan(id string) access.WritePlan { return access.ProjectRow("providers", id) }
func revokePlan(id string) access.WritePlan   { return providerPlan(id).Authority() }
func disablePlan(id string) access.WritePlan  { return providerPlan(id).Publish() }
