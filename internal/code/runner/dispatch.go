package runner

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/sessions"
)

func (s *Service) AuthorizeRunner(ctx context.Context, account code.Account, dispatch code.Dispatch, revision string) error {
	vendor, ok := adapter.Lookup(dispatch.Adapter)
	endpoint, served := vendor.Endpoint(dispatch.ClientPath)
	if !ok || !adapter.IsRunner(dispatch.Adapter) || !served || endpoint.Protocol != dispatch.Protocol || !account.Enabled || account.ID != account.ProviderID || account.CredentialID != "" || account.Principal == "" {
		return errOffline
	}
	var eligible bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM olp.code_plan_accounts live JOIN olp.code_plugin_runners r ON r.id=live.account_id
		JOIN olp.code_routes route ON route.latest_revision_id=live.revision_id
		WHERE live.revision_id=$1 AND live.account_id=$2 AND r.project_id=$3 AND r.identity_id=$4 AND r.profile_id=$5
	)`, revision, account.ID, account.ProjectID, account.Principal, dispatch.Adapter).Scan(&eligible)
	if err != nil || !eligible {
		return errOffline
	}
	return nil
}

type grant struct {
	pool, identity string
	profile        code.Adapter
}

func (s *Service) grant(ctx context.Context, id string, attempt code.Attempt, root string) (grant, error) {
	var g grant
	err := s.pool.QueryRow(ctx, `SELECT live.pool_id::text,r.identity_id::text,r.profile_id
		FROM olp.code_attempts t
		LEFT JOIN olp.code_bindings b ON b.id=t.binding_id
		LEFT JOIN olp.code_paid_bindings paid ON paid.id=t.paid_binding_id
		JOIN olp.code_routes route ON route.id=t.route_id AND route.latest_revision_id=t.route_revision_id AND route.project_id=t.project_id
		JOIN olp.code_published_accounts live ON live.revision_id=t.route_revision_id AND live.account_id=$2
		JOIN olp.code_plugin_runners r ON r.id=live.account_id AND r.project_id=t.project_id
		JOIN olp.code_pool_keys pk ON pk.pool_id=live.pool_id AND pk.api_key_id=t.api_key_id
		JOIN olp.api_keys k ON k.id=t.api_key_id JOIN olp.users u ON u.id=k.created_by
		LEFT JOIN olp.workload_issuers wi ON wi.id=k.workload_issuer_id
		WHERE t.id=$1 AND t.model=$3
		AND ((t.account_id=$2 AND r.billing='included' AND b.root_id=$6 AND b.retired_at IS NULL)
			OR (paid.runner_id=$2 AND r.billing='metered' AND paid.root_id=$6 AND paid.retired_at IS NULL
				AND paid.provider_id=t.paid_provider_id AND paid.slot_id=t.paid_slot_id)) AND t.state='uncertain' AND t.finished_at IS NULL
		AND t.api_key_id=$4 AND t.route_revision_id=$5
		AND r.session_id=$7 AND live.models ? t.model AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>now())
		AND `+sessions.LiveKeyIssuerCondition,
		attempt.ID, attempt.AccountID, attempt.Model, attempt.APIKeyID, attempt.RouteRevisionID, root, id).Scan(&g.pool, &g.identity, &g.profile)
	return g, err
}

func (s *Service) FetchRunner(ctx context.Context, attempt code.Attempt, wire code.Protocol, sessionID string, headers http.Header, body []byte) (*http.Response, error) {
	c, node, err := s.online(ctx, attempt.AccountID)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return s.remote(ctx, node, remoteRequest{Fetch: &remoteAttempt{ID: attempt.ID, Model: attempt.Model, RevisionID: attempt.RouteRevisionID, KeyID: attempt.APIKeyID, RootID: sessionID, Protocol: wire, Body: body, Headers: headers}})
	}
	return s.fetch(ctx, c, attempt, wire, sessionID, headers, body)
}

func (s *Service) fetch(ctx context.Context, c *session, attempt code.Attempt, wire code.Protocol, sessionID string, headers http.Header, body []byte) (*http.Response, error) {
	if err := c.acquire(ctx); err != nil {
		return nil, err
	}
	g, err := s.grant(ctx, c.id, attempt, sessionID)
	vendor, ok := adapter.Lookup(g.profile)
	if err != nil || !ok || !adapter.IsRunner(g.profile) || !vendor.ServesModel(wire, attempt.Model) {
		c.done()
		return nil, errOffline
	}
	if _, err := s.pool.Exec(ctx, `UPDATE olp.code_plugin_runners SET last_active_at=now() WHERE id=$1 AND session_id=$2`, c.runnerID, c.id); err != nil {
		c.done()
		return nil, err
	}
	run, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.pool, c.cancel = g.pool, cancel
	c.mu.Unlock()
	resp, err := c.post(run, "fetch", protocol.Inference{Attempt: attempt.ID, Identity: g.identity, Model: attempt.Model, Protocol: adapter.RunnerProtocol(g.profile), Session: sessionID, Body: body}, headers)
	if err != nil {
		s.finish(ctx, c)
		return nil, errOffline
	}
	resp.Body = &stream{ReadCloser: resp.Body, finish: sync.OnceFunc(func() { s.finish(ctx, c) })}
	return resp, nil
}

type stream struct {
	io.ReadCloser
	finish func()
}

func (s *stream) Close() error {
	err := s.ReadCloser.Close()
	s.finish()
	return err
}

func (s *Service) finish(parent context.Context, c *session) {
	defer c.done()
	select {
	case <-c.peer.Done():
		return
	default:
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	snap, err := c.request(ctx, "snapshot", nil)
	if err != nil || s.checkpoint(ctx, c, snap, "fetch") != nil {
		_ = c.peer.Close()
	}
}
