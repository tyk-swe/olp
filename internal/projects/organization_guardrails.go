package projects

import (
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
)

func (s *Server) organizationKeyGuardrailsPolicy(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "organization_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Organization(id, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	var policy json.RawMessage
	var etag string
	err = s.access.Pool.QueryRow(
		r.Context(),
		"SELECT COALESCE(key_guardrails_policy,'null'::jsonb),etag::text FROM olp.organizations WHERE id=$1",
		id,
	).Scan(&policy, &etag)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(map[string]any{"policy": policy, "etag": etag}, etag), nil
}

func (s *Server) putOrganizationKeyGuardrailsPolicy(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "organization_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var body struct {
		Policy json.RawMessage `json:"policy"`
	}
	if err = httpkit.Decode(r, &body); err != nil {
		return httpkit.Reply{}, err
	}
	if len(body.Policy) == 0 {
		return httpkit.Reply{}, problem.Invalid("policy", "A policy or explicit null is required.")
	}
	var policy *authority.KeyGuardrailsPolicy
	if err = oif.DecodeStrict(body.Policy, &policy); err != nil {
		return httpkit.Reply{}, problem.Invalid("policy", "The key guardrails policy is invalid.")
	}
	normalized, err := policy.Normalized()
	if err != nil {
		return httpkit.Reply{}, err
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return httpkit.Reply{}, err
	}
	type lockedOrgGuardrails struct {
		etag   string
		before json.RawMessage
	}
	return access.Transact(s.access, r, access.Row("organizations", id), func(tx pgx.Tx, p authz.Principal) (lockedOrgGuardrails, error) {
		if err := p.Organization(id, authz.Change); err != nil {
			return lockedOrgGuardrails{}, err
		}
		var locked lockedOrgGuardrails
		err := tx.QueryRow(
			r.Context(),
			"SELECT etag::text,COALESCE(key_guardrails_policy,'null'::jsonb) FROM olp.organizations WHERE id=$1 FOR UPDATE",
			id,
		).Scan(&locked.etag, &locked.before)
		return locked, err
	}, func(tx pgx.Tx, _ authz.Principal, locked lockedOrgGuardrails) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, locked.etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		nextETag := ids.New()
		if _, err := tx.Exec(
			r.Context(),
			"UPDATE olp.organizations SET key_guardrails_policy=NULLIF($2::jsonb,'null'::jsonb),etag=$3,updated_at=now() WHERE id=$1",
			id, encoded, nextETag,
		); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		event := access.Event{
			Action:   "organization.key_guardrails_policy.update",
			Resource: "organization",
			ID:       id,
			Before:   locked.before,
			After:    normalized,
		}
		return httpkit.Detail(map[string]any{"policy": normalized, "etag": nextETag}, nextETag), event, nil
	})
}
