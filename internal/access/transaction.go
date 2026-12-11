package access

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type command string

const (
	update    command = "mutate"
	remove    command = "remove"
	run       command = "run"
	preflight command = "preflight"
	public    command = "public"
)

var duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
	Name: "olp_management_transaction_duration_seconds",
	Help: "Time from opening a management transaction through commit or rollback.",
}, []string{"command", "outcome"})

func TransactionMetrics() prometheus.Collector { return duration }

func writeBusy() error {
	return problem.Fail(http.StatusServiceUnavailable, "management_write_busy", "Another write is in progress. Retry shortly.")
}

func write[T any](s *Server, r *http.Request, plan WritePlan, kind command, step func(pgx.Tx, authz.Principal) (T, bool, error)) (T, error) {
	result, err := execute(s, r, plan, kind, step)
	if database.LockBusy(err) {
		return *new(T), writeBusy()
	}
	return result, err
}

func execute[T any](s *Server, r *http.Request, plan WritePlan, kind command, step func(pgx.Tx, authz.Principal) (T, bool, error)) (T, error) {
	var zero T
	ctx := r.Context()
	caller, admitted := ctx.Value(requirementKey{}).(admission)
	if kind != public && !admitted {
		return zero, fmt.Errorf("%s was not admitted by a secured route", r.Pattern)
	}
	scoped := plan.forCaller(caller, r.Header.Get("Idempotency-Key"))
	owners, err := scoped.resolve(ctx, s.Pool)
	if err != nil {
		return zero, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	start := time.Now()
	outcome := "rollback"
	defer func() {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		duration.WithLabelValues(string(kind), outcome).Observe(time.Since(start).Seconds())
	}()
	if _, err := tx.Exec(ctx, `SELECT set_config('lock_timeout','2s',true)
		WHERE current_setting('lock_timeout')::interval NOT BETWEEN interval '1 ms' AND interval '2 seconds'`); err != nil {
		return zero, err
	}
	if err := scoped.acquire(ctx, tx, owners); err != nil {
		return zero, err
	}
	var p authz.Principal
	if admitted {
		principal, err := s.reauthorize(r, tx, caller)
		if err != nil {
			return zero, err
		}
		p = principal
	}
	result, commit, err := step(tx, p)
	if !commit {
		return result, err
	}
	if commitErr := tx.Commit(ctx); commitErr != nil {
		return zero, commitErr
	}
	outcome = "commit"
	return result, err
}
