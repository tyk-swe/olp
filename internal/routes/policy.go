package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

const policyETag = "00000000-0000-0000-0000-000000000000"

type policyView struct {
	Policy     *routing.Policy `json:"policy"`
	ETag       string          `json:"etag"`
	Configured bool            `json:"configured"`
}

func policyOrDefault(p *routing.Policy) *routing.Policy {
	if p == nil {
		return &routing.Policy{}
	}
	return p
}

func SamePolicy(a, b *routing.Policy) bool {
	left, _ := json.Marshal(policyOrDefault(a))
	right, _ := json.Marshal(policyOrDefault(b))
	return bytes.Equal(left, right)
}

// policyScope names the policy a request addresses and the operation writing
// it requires: the installation policy is an installation setting, a route
// draft's is configuration, and an API key's is key management.
func policyScope(r *http.Request) (string, string, authz.Operation, error) {
	scope := r.PathValue("scope")
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return "", "", 0, err
	}
	operation := authz.Configure
	switch scope {
	case "installation":
		if id != uuid.Nil.String() {
			return "", "", 0, problem.Invalid("id", "Installation policy uses the nil UUID")
		}
		operation = authz.Settings
	case "route-draft":
	case "api-key":
		operation = authz.Keys
	default:
		return "", "", 0, problem.Fail(404, "not_found", "Unknown policy scope")
	}
	return scope, id, operation, nil
}
func policyProject(ctx context.Context, q database.Queryer, scope, id string) (*string, error) {
	if scope == "installation" {
		return nil, nil
	}
	table := "route_drafts"
	if scope == "api-key" {
		table = "api_keys"
	}
	var project *string
	err := q.QueryRow(ctx, "SELECT project_id::text FROM olp."+table+" WHERE id=$1", id).Scan(&project)
	return project, err
}
func loadPolicy(ctx context.Context, q database.Queryer, scope, id string, lock bool) (*routing.Policy, string, error) {
	etag := policyETag
	if scope != "installation" {
		table := "route_drafts"
		if scope == "api-key" {
			table = "api_keys"
		}
		query := "SELECT etag::text FROM olp." + table + " WHERE id=$1"
		if lock {
			query += " FOR UPDATE"
		}
		if e := q.QueryRow(ctx, query, id).Scan(&etag); e != nil {
			return nil, "", e
		}
	}
	var data []byte
	var storedETag string
	query := "SELECT policy,etag::text FROM olp.routing_policies WHERE scope=$1 AND scope_id=$2"
	if lock {
		query += " FOR UPDATE"
	}
	err := q.QueryRow(ctx, query, scope, id).Scan(&data, &storedETag)
	if errors.Is(err, pgx.ErrNoRows) {
		return &routing.Policy{}, etag, nil
	}
	if err != nil {
		return nil, "", err
	}
	if scope == "installation" {
		etag = storedETag
	}
	var p routing.Policy
	err = json.Unmarshal(data, &p)
	return &p, etag, err
}
func (s *Server) policy(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	scope, id, _, err := policyScope(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	project, err := policyProject(r.Context(), s.Access.Pool, scope, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(project, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	policy, etag, err := loadPolicy(r.Context(), s.Access.Pool, scope, id, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var configured bool
	if err = s.Access.Pool.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM olp.routing_policies WHERE scope=$1 AND scope_id=$2 AND configured)", scope, id).Scan(&configured); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(policyView{Policy: policyOrDefault(policy), ETag: etag, Configured: configured}, etag), nil
}
func (s *Server) putPolicy(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return s.writePolicy(r, false)
}

func (s *Server) deletePolicy(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return s.writePolicy(r, true)
}

func (s *Server) writePolicy(r *http.Request, remove bool) (httpkit.Reply, error) {
	scope, id, operation, err := policyScope(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var policy routing.Policy
	if !remove {
		if err = httpkit.Decode(r, &policy); err != nil {
			return httpkit.Reply{}, err
		}
		if err = policy.Validate(); err != nil {
			return httpkit.Reply{}, err
		}
	}
	a := s.Access
	return access.Mutate(a, r, policyPlan(scope, id), policy, func(tx pgx.Tx, principal authz.Principal) (struct{}, error) {
		if err = principal.Authorize(operation); err != nil {
			return struct{}{}, err
		}
		// The stored reply discloses the policy, so the caller must still reach
		// the scoped resource's project before a replay is served.
		project, err := policyProject(r.Context(), tx, scope, id)
		if err != nil {
			return struct{}{}, err
		}
		if err := principal.Project(project, authz.Change); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, nil
	}, func(tx pgx.Tx, principal authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		_, etag, err := loadPolicy(r.Context(), tx, scope, id, true)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err = httpkit.Match(r, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		previous := etag
		etag = ids.New()
		data, _ := json.Marshal(policy)
		if remove {
			data = []byte(`{}`)
		}
		if _, err = tx.Exec(r.Context(), `INSERT INTO olp.routing_policies(scope,scope_id,policy,etag,updated_by,configured) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(scope,scope_id) DO UPDATE SET policy=excluded.policy,etag=excluded.etag,updated_by=excluded.updated_by,configured=excluded.configured,updated_at=now()`, scope, id, data, etag, principal.UserID(), !remove); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		switch scope {
		case "route-draft":
			_, err = tx.Exec(r.Context(), "UPDATE olp.route_drafts SET etag=$2,state='draft',updated_at=now() WHERE id=$1", id, etag)
		case "api-key":
			err = keys.SetETag(r.Context(), tx, id, etag)
		}
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if scope != "route-draft" {
			if _, err = release.Publish(r.Context(), tx, principal.UserID()); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		action := "routing_policy.update"
		if remove {
			action = "routing_policy.delete"
		}
		reply := httpkit.Detail(policyView{Policy: &policy, ETag: etag, Configured: true}, etag)
		if remove {
			reply = httpkit.Reply{Status: http.StatusNoContent}
		}
		if scope != "installation" {
			reply.ParentMutation = &httpkit.ParentMutation{Previous: previous, Current: etag}
		}
		return reply, access.Event{Action: action, Resource: scope, ID: id}, nil
	})
}

func policyPlan(scope, id string) access.WritePlan {
	switch scope {
	case "route-draft":
		return access.ProjectRow("route_drafts", id)
	case "api-key":
		return access.ProjectRow("api_keys", id).Publish()
	default:
		return access.Change("routing_policies", id).Publish()
	}
}
