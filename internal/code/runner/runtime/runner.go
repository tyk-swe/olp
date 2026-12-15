package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type runner struct {
	id, fingerprint, provider, build, bundle, options string
	ref                                               ContainerRef
	desired                                           protocol.DesiredState
	state                                             protocol.RuntimeState
	online, authorized                                bool
	active                                            time.Time
}

type transition struct {
	fingerprint string
	ref         ContainerRef
	desired     protocol.DesiredState
	state       protocol.RuntimeState
	detail      string
}

type runnerStore interface {
	load(context.Context, string) (runner, error)
	update(context.Context, runner, transition) error
}

type postgres struct{ pool *pgxpool.Pool }

func (p postgres) load(ctx context.Context, id string) (runner, error) {
	var r runner
	err := p.pool.QueryRow(ctx, `SELECT r.id::text,r.fingerprint,r.provider,b.digest,coalesce(b.bundle_digest,''),r.options::text,
		coalesce(r.container_ref,''),r.desired_state,r.runtime_state,a.online,a.authorized,coalesce(r.last_active_at,r.created_at)
		FROM olp.code_plugin_runners r JOIN olp.code_plugin_builds b ON b.id=r.build_id
		JOIN olp.code_plugin_authority a ON a.id=r.id
		WHERE r.id=$1 AND r.execution_mode='container' AND r.placement='managed'`, id).Scan(
		&r.id, &r.fingerprint, &r.provider, &r.build, &r.bundle, &r.options, &r.ref, &r.desired, &r.state, &r.online, &r.authorized, &r.active)
	if errors.Is(err, pgx.ErrNoRows) {
		return runner{}, problem.Fail(404, "runner_not_found", "Managed runner not found.")
	}
	return r, err
}

func (p postgres) update(ctx context.Context, r runner, t transition) error {
	tag, err := p.pool.Exec(ctx, `UPDATE olp.code_plugin_runners SET fingerprint=$3,container_ref=nullif($4,''),
		desired_state=$5,runtime_state=CASE WHEN runtime_state='running' AND $6='starting' AND fingerprint=$3 THEN 'running' ELSE $6 END,last_error=nullif($7,''),
		session_id=CASE WHEN fingerprint=$3 THEN session_id END,
		online_until=CASE WHEN fingerprint=$3 THEN online_until END,
		last_active_at=CASE WHEN $6 IN ('starting','running') THEN now() ELSE last_active_at END
		WHERE id=$1 AND fingerprint=$2 AND execution_mode='container' AND placement='managed'
		AND (runtime_state=$8 OR (runtime_state='offline' AND fingerprint<>$3 AND $8 IN ('running','starting'))
 OR (runtime_state='running' AND $8='starting' AND fingerprint=$3)) AND coalesce(container_ref,'')=$9`, r.id, r.fingerprint, t.fingerprint, t.ref, t.desired, t.state, t.detail, r.state, r.ref)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errBusy
	}
	return nil
}

func (o *Orchestrator) EnsureOnline(ctx context.Context, id string) error {
	result := o.wakes.DoChan(id, func() (any, error) {
		if o.driver == nil {
			return nil, o.relayWake(context.WithoutCancel(ctx), id)
		}
		return nil, o.wake(context.WithoutCancel(ctx), id, false, false)
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case res := <-result:
		return res.Err
	}
}

func (o *Orchestrator) Start(ctx context.Context, id string) error {
	return o.wake(ctx, id, true, false)
}

func (o *Orchestrator) Restart(ctx context.Context, id string) error {
	return o.wake(ctx, id, true, true)
}

func (o *Orchestrator) Stop(ctx context.Context, id string) error {
	if o.driver == nil {
		return ErrDisabled
	}
	unlock, err := o.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	r, err := o.runners.load(ctx, id)
	if err != nil {
		return err
	}
	return o.stop(ctx, r, protocol.DesiredStopped, protocol.RuntimeStopped, "")
}

func (o *Orchestrator) stop(ctx context.Context, r runner, desired protocol.DesiredState, state protocol.RuntimeState, detail string) error {
	if r.ref != "" {
		if err := o.driver.Stop(ctx, r.ref); err != nil {
			return err
		}
	}
	err := o.runners.update(ctx, r, transition{protocol.Digest([]byte(Token())), "", desired, state, detail})
	if err == nil {
		o.NotifyEvent(r.id, string(state))
	}
	return err
}

func (o *Orchestrator) wake(parent context.Context, id string, explicit, restart bool) error {
	if o.driver == nil {
		return ErrDisabled
	}
	ctx, cancel := context.WithTimeout(parent, o.config.WakeTimeout)
	defer cancel()
	events := o.SubscribeEvents(ctx, id)
	unlock, err := o.lock(ctx, id)
	if errors.Is(err, errBusy) && !explicit {
		return o.waitPeer(ctx, id, events)
	}
	if err != nil {
		return err
	}
	defer unlock()
	r, err := o.runners.load(ctx, id)
	if err != nil {
		return err
	}
	if err := r.canWake(explicit); err != nil {
		return err
	}
	if !restart && r.online && r.state == protocol.RuntimeRunning {
		return o.runners.update(ctx, r, transition{r.fingerprint, r.ref, protocol.DesiredRunning, protocol.RuntimeRunning, ""})
	}
	return o.launch(ctx, r, events)
}

func (o *Orchestrator) launch(ctx context.Context, r runner, events <-chan string) error {
	id := r.id
	if r.bundle == "" {
		return problem.Fail(409, "missing_bundle", "Stage this build before starting it.")
	}
	secret := Token()
	proxy, err := o.proxy("runner", secret)
	if err != nil {
		return err
	}
	if r.ref != "" {
		if err := o.driver.Stop(ctx, r.ref); err != nil {
			return err
		}
	}
	hash := protocol.Digest([]byte(secret))
	if err := o.runners.update(ctx, r, transition{hash, "", protocol.DesiredRunning, protocol.RuntimeStarting, ""}); err != nil {
		return err
	}
	starting := runner{id: id, fingerprint: hash, state: protocol.RuntimeStarting}
	ref, err := o.startContainer(ctx, func() (ContainerRef, error) {
		return o.driver.StartRunner(ctx, RunnerSpec{
			RunnerID: id, Token: secret, ServerURL: o.config.ServerURL, ProxyURL: proxy,
			BundleDigest: r.bundle, BuildDigest: r.build, Provider: r.provider, OptionsJSON: r.options,
		})
	})
	if err != nil {
		return o.failedWake(ctx, starting, ref, err)
	}
	if err := o.runners.update(ctx, starting, transition{hash, ref, protocol.DesiredRunning, protocol.RuntimeStarting, ""}); err != nil {
		return o.failedWake(ctx, starting, ref, err)
	}
	launched := runner{id: id, fingerprint: hash, state: protocol.RuntimeStarting, ref: ref}
	o.NotifyEvent(id, "starting")
	if err := waitReady(ctx, events); err != nil {
		return o.failedWake(ctx, launched, ref, err)
	}
	if err := o.runners.update(ctx, launched, transition{hash, ref, protocol.DesiredRunning, protocol.RuntimeRunning, ""}); err != nil {
		return o.failedWake(ctx, launched, ref, err)
	}
	return nil
}

func (o *Orchestrator) waitPeer(ctx context.Context, id string, events <-chan string) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		r, err := o.runners.load(ctx, id)
		if err != nil {
			return err
		}
		if !r.authorized {
			return problem.Forbidden()
		}
		if r.online && r.state == protocol.RuntimeRunning {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-events:
			if !ok {
				return ctx.Err()
			}
			if event == "ready" {
				return nil
			}
			if event == "error" || event == "stopped" {
				return errBusy
			}
		case <-ticker.C:
		}
	}
}

func waitReady(ctx context.Context, events <-chan string) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-events:
			if !ok {
				return ctx.Err()
			}
			switch event {
			case "ready":
				return nil
			case "error", "stopped":
				return errors.New("runner failed to become ready")
			}
		}
	}
}

func (o *Orchestrator) failedWake(parent context.Context, r runner, ref ContainerRef, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer cancel()
	detail := "Runner failed to start"
	if ref != "" {
		l, _ := o.logs(ctx, ref, 100)
		detail += "\n" + l.Stderr + l.Stdout
	}
	cleanup := o.remove(ctx, ref)
	err := o.runners.update(ctx, r, transition{protocol.Digest([]byte(Token())), "", protocol.DesiredRunning, protocol.RuntimeError, detail})
	o.NotifyEvent(r.id, "error")
	return errors.Join(cause, cleanup, err)
}

func (o *Orchestrator) remove(ctx context.Context, ref ContainerRef) error {
	if ref == "" {
		return nil
	}
	return o.driver.Stop(ctx, ref)
}
