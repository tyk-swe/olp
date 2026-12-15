package runtime

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type retry struct {
	attempts int
	last     time.Time
}

type reconciler struct {
	*Orchestrator
	crashes map[string]retry
}

func (o *Orchestrator) Run(ctx context.Context) {
	if o.driver == nil {
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	loop := reconciler{o, make(map[string]retry)}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-prune.C:
			if _, err := o.bundles.PruneUnreferenced(ctx, now.Add(-time.Hour)); err != nil && ctx.Err() == nil {
				o.log.Warn("runner bundle cleanup failed", "error", err)
			}
		case <-ticker.C:
			if err := loop.tick(ctx); err != nil && ctx.Err() == nil {
				o.log.Warn("runner reconciliation failed", "error", err)
			}
		}
	}
}

func (c reconciler) tick(ctx context.Context) error {
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext('olp.code_plugin_runners'))`).Scan(&locked); err != nil || !locked {
		return err
	}
	refs, listErr := c.driver.ListManaged(ctx)
	rows, err := tx.Query(ctx, `SELECT id::text,coalesce(container_ref,''),false,false FROM olp.code_plugin_runners
		WHERE execution_mode='container' AND placement='managed' AND (container_ref IS NOT NULL OR desired_state='running')
		UNION ALL SELECT id::text,coalesce(container_ref,''),true,expires_at<=now() FROM olp.code_plugin_stage_jobs
		WHERE status IN ('queued','staging') OR (status IN ('ready','failed') AND expires_at<=now())`)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[trackedRow])
	if err != nil {
		return err
	}
	known := make(map[ContainerRef]bool, len(items))
	for _, item := range items {
		known[item.Ref] = true
		if err := c.check(ctx, item); err != nil && !errors.Is(err, errBusy) {
			c.log.Warn("container reconciliation failed", "id", item.ID, "error", err)
		}
	}
	if listErr != nil {
		return listErr
	}
	for _, ref := range refs {
		if known[ref] {
			continue
		}
		var reserved bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM olp.code_plugin_runners WHERE container_ref=$1 OR (runtime_state='starting' AND container_ref IS NULL))
		OR EXISTS(SELECT FROM olp.code_plugin_stage_jobs WHERE container_ref=$1 OR (status='staging' AND container_ref IS NULL))`, ref).Scan(&reserved)
		if err != nil {
			return err
		}
		if !reserved {
			if err := c.driver.Stop(ctx, ref); err != nil {
				c.log.Warn("orphan removal failed", "error", err)
			}
		}
	}
	return nil
}

type trackedRow struct {
	ID             string
	Ref            ContainerRef
	Stage, Expired bool
}

func (c reconciler) check(ctx context.Context, item trackedRow) error {
	if item.Stage {
		return c.checkStage(ctx, item)
	}
	unlock, err := c.lock(ctx, item.ID)
	if err != nil {
		return err
	}
	defer unlock()
	r, err := c.runners.load(ctx, item.ID)
	if err != nil {
		return err
	}
	if !r.authorized || r.desired == protocol.DesiredStopped {
		return c.stop(ctx, r, protocol.DesiredStopped, protocol.RuntimeStopped, "")
	}
	if r.desired == protocol.DesiredSleeping {
		return c.stop(ctx, r, protocol.DesiredSleeping, protocol.RuntimeSleeping, "")
	}
	if r.state == protocol.RuntimeStarting && time.Since(r.active) < c.config.WakeTimeout {
		return nil
	}
	return c.checkRunner(ctx, r)
}

func (c reconciler) checkStage(ctx context.Context, item trackedRow) error {
	if item.Expired {
		tag, err := c.pool.Exec(ctx, `UPDATE olp.code_plugin_stage_jobs SET status='expired',updated_at=now(),bundle_digest=NULL,container_ref=NULL
		WHERE id=$1 AND expires_at<=now() AND status IN ('queued','staging','ready','failed')`, item.ID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		c.NotifyEvent(item.ID, "expired")
		return c.remove(ctx, item.Ref)
	}
	if item.Ref == "" {
		return nil
	}
	state, err := c.driver.Inspect(ctx, item.Ref)
	if !exited(state, err) {
		return err
	}
	l, _ := c.logs(ctx, item.Ref, 100)
	return c.failStage(ctx, item.ID, item.Ref, fmt.Sprintf("Stage container exited before completion (code %d)", state.ExitCode), l.Stderr+l.Stdout)
}

func exited(s ContainerState, err error) bool {
	return errors.Is(err, ErrNotFound) || err == nil && (s.State == "exited" || s.State == "dead")
}

const maxRetries = 3

func (c reconciler) checkRunner(ctx context.Context, r runner) error {
	previous := c.crashes[r.id]
	if r.ref == "" && r.state == protocol.RuntimeError && (previous.attempts == 0 || previous.attempts >= maxRetries) {
		delete(c.crashes, r.id)
		return nil
	}
	if r.ref != "" {
		state, err := c.driver.Inspect(ctx, r.ref)
		if !exited(state, err) {
			if err != nil {
				return err
			}
			if r.state == protocol.RuntimeRunning && r.online {
				if time.Since(previous.last) > time.Minute {
					delete(c.crashes, r.id)
				}
				if c.config.IdleTimeout > 0 && time.Since(r.active) > c.config.IdleTimeout {
					return c.stop(ctx, r, protocol.DesiredSleeping, protocol.RuntimeSleeping, "")
				}
				return nil
			}
			if time.Since(r.active) < c.config.WakeTimeout {
				return nil
			}
		}
		if previous.attempts >= maxRetries {
			l, _ := c.logs(ctx, r.ref, 100)
			detail := fmt.Sprintf("Runner exited (code %d)\n%s%s", state.ExitCode, l.Stderr, l.Stdout)
			return c.stop(ctx, r, protocol.DesiredRunning, protocol.RuntimeError, detail)
		}
	}
	c.crashes[r.id] = retry{previous.attempts + 1, time.Now()}
	wake, cancel := context.WithTimeout(ctx, c.config.WakeTimeout)
	defer cancel()
	return c.launch(wake, r, c.SubscribeEvents(wake, r.id))
}
