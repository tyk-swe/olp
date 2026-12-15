package runner

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func (s *Service) claim(ctx context.Context, fingerprint string) (*session, protocol.Initialize, error) {
	c := &session{id: ids.New(), gate: make(chan struct{}, 1)}
	var identity string
	var state []byte
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var stored bool
		err := tx.QueryRow(ctx, `UPDATE olp.code_plugin_runners r
		SET session_id=$2,online_until=now()+interval '75 seconds',signed_in=false
		FROM olp.code_plugin_authority a WHERE r.fingerprint=$1 AND a.id=r.id AND a.authorized
		AND r.desired_state='running'
 AND (r.identity_id IS NULL OR r.discovery->>'signed_in'='true')
		AND (r.online_until IS NULL OR r.online_until<=now())
		RETURNING r.id::text,r.build_id::text,a.digest,r.provider,r.placement,r.settings_digest,r.fingerprint,
		coalesce(r.identity_id::text,''),r.state_id IS NOT NULL`, fingerprint, c.id).
			Scan(&c.runnerID, &c.buildID, &c.pairing.BuildDigest, &c.pairing.Provider, &c.pairing.Placement, &c.pairing.SettingsDigest, &c.pairing.Fingerprint, &identity, &stored)
		if err != nil || !stored {
			return err
		}
		if c.pairing.Placement != protocol.Managed || s.secrets.Keys == nil {
			return errOffline
		}
		data, err := s.secrets.Keys.Read(ctx, tx, s.secrets.Installation, c.runnerID, secrets.ProviderCredential)
		if err != nil {
			return err
		}
		state = data
		c.digest = protocol.Digest(data)
		return nil
	})
	if err != nil {
		return nil, protocol.Initialize{}, err
	}
	return c, protocol.Initialize{Pairing: c.pairing, Identity: identity, State: state}, nil
}

func (s *Service) heartbeat(parent context.Context, c *session) bool {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if err := c.peer.Ping(ctx); err != nil {
		return false
	}
	tag, err := s.pool.Exec(ctx, `UPDATE olp.code_plugin_runners r SET online_until=now()+interval '25 seconds',
 last_active_at=CASE WHEN $3 THEN now() ELSE last_active_at END
		FROM olp.code_plugin_authority a WHERE a.id=r.id AND a.authorized AND r.id=$1 AND r.session_id=$2`, c.runnerID, c.id, len(c.gate) > 0)
	return err == nil && tag.RowsAffected() == 1
}

func validSnapshot(snap protocol.Snapshot, placement string) bool {
	status := snap.Result.Status
	if (status.SignedIn || snap.Identity != "") && !ids.Valid(snap.Identity) ||
		status.Models == nil || status.Methods == nil || len(status.Methods) > 128 || len(status.Models) > 10000 {
		return false
	}
	if len(snap.State) > 0 && (placement != protocol.Managed || !json.Valid(snap.State)) {
		return false
	}
	if placement == protocol.Managed && status.SignedIn && len(snap.State) == 0 {
		return false
	}
	supported := []code.Protocol{code.ProtocolResponses, code.ProtocolChat, code.ProtocolMessages, code.ProtocolGemini}
	for _, m := range status.Models {
		if m.ID == "" || len(m.ID) > 200 || !slices.Contains(supported, m.Protocol) {
			return false
		}
	}
	return true
}

func (s *Service) checkpoint(ctx context.Context, c *session, snap protocol.Snapshot, operation protocol.CommandKind) error {
	if !validSnapshot(snap, c.pairing.Placement) {
		return errors.New("invalid provider status")
	}
	digest := protocol.Digest(snap.State)
	changed := len(snap.State) > 0 && digest != c.digest
	if !changed && operation == "fetch" && snap.Result.Status.SignedIn {
		return nil
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if changed {
			if s.secrets.Keys == nil {
				return errOffline
			}
			if err := s.secrets.Keys.Store(ctx, tx, s.secrets.Installation, c.runnerID, secrets.ProviderCredential, snap.State, nil); err != nil {
				return err
			}
		}
		discover := operation == "initialize" || operation == protocol.KindRefresh || operation == protocol.KindAnswer || operation == protocol.KindStart
		if err := updateStatus(ctx, tx, c, snap, changed, discover); err != nil {
			return err
		}
		if operation == protocol.KindUsage {
			return recordUsage(ctx, tx, c.runnerID, snap.Result.Status.Quota)
		}
		return nil
	})
	if err == nil && s.Orchestrator != nil {
		if operation == "initialize" {
			s.Orchestrator.NotifyReady(c.runnerID)
		} else if operation != "fetch" || !snap.Result.Status.SignedIn {
			s.Orchestrator.NotifyEvent(c.runnerID, "signed_in")
		}
	}
	if err == nil && changed {
		c.digest = digest
	}
	return err
}

func updateStatus(ctx context.Context, tx pgx.Tx, c *session, snap protocol.Snapshot, changed, discover bool) error {
	status := snap.Result.Status
	data, err := json.Marshal(status)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE olp.code_plugin_runners r SET
		runtime_state='running',last_active_at=now(),last_error=NULL,
 signed_in=$3,identity_id=coalesce(r.identity_id,nullif($4,'')::uuid),
		state_id=CASE WHEN $5 THEN r.id ELSE r.state_id END,
		generation=r.generation+CASE WHEN $5 OR (r.identity_id IS NULL AND $3) THEN 1 ELSE 0 END,
		discovery=$6::jsonb,discovered_at=CASE WHEN $7 AND $3 AND NOT $8 THEN now() ELSE r.discovered_at END,
		available_models=CASE WHEN $7 AND NOT $8 THEN coalesce((
			SELECT jsonb_agg(m->>'id') FROM jsonb_array_elements($6::jsonb->'models') m
			WHERE r.profile_id IS NULL OR `+adapter.SQLRunnerProtocol("r.profile_id")+`=m->>'protocol'
		), '[]'::jsonb) WHEN r.profile_id IS NULL THEN NULL ELSE r.available_models END
		FROM olp.code_plugin_authority a WHERE a.id=r.id AND a.authorized AND r.id=$1 AND r.session_id=$2
		AND r.desired_state='running' AND (r.identity_id IS NULL OR r.identity_id::text=$4)`, c.runnerID, c.id, status.SignedIn, snap.Identity, changed, data, discover, status.Fallback)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errOffline
	}
	return nil
}
