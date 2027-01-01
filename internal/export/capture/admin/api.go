package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/export/capture"
	"github.com/tyk-swe/olp/internal/export/destination"
	destinationadmin "github.com/tyk-swe/olp/internal/export/destination/admin"
	"github.com/tyk-swe/olp/internal/platform/database"
)

const maxPolicies = 1000

type API struct {
	server *access.Server
}

func NewAPI(server *access.Server) *API {
	return &API{server: server}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/observability/capture-sinks", a.sinks)
	a.server.Route(mux, "GET /api/v1/observability/capture", a.configuration)
	a.server.Route(mux, "PATCH /api/v1/observability/capture", a.updateConfiguration)
	a.server.Route(mux, "GET /api/v1/observability/capture-policies", a.list)
	a.server.Route(mux, "POST /api/v1/observability/capture-policies", a.create)
	a.server.Route(mux, "GET /api/v1/observability/capture-policies/{capture_policy_id}", a.detail)
	a.server.Route(mux, "PATCH /api/v1/observability/capture-policies/{capture_policy_id}", a.update)
	a.server.Route(mux, "DELETE /api/v1/observability/capture-policies/{capture_policy_id}", a.delete)
}

type sinkOption struct {
	ID   string           `json:"export_sink_id"`
	Name string           `json:"name"`
	Type destination.Type `json:"type"`
}

type configuration struct {
	Enabled bool   `json:"enabled"`
	ETag    string `json:"etag"`
}

type redactNames []string

func (n *redactNames) UnmarshalJSON(raw []byte) error {
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil {
		return err
	}
	if names == nil {
		return errors.New("redact must be an array")
	}
	*n = names
	return nil
}

type createRequest struct {
	ProjectID                *string           `json:"project_id"`
	Route                    *string           `json:"route_slug"`
	SinkID                   string            `json:"sink"`
	SampleRatio              string            `json:"sample_ratio"`
	Include                  []capture.Include `json:"include"`
	Redact                   redactNames       `json:"redact"`
	KeyIDs                   []string          `json:"key_ids"`
	EndUsers                 []string          `json:"end_user_digests"`
	MaxBytes                 int               `json:"max_bytes"`
	Enabled                  *bool             `json:"enabled"`
	ExpiresAt                *time.Time        `json:"expires_at"`
	LocalRetentionEnabled    bool              `json:"local_retention_enabled"`
	LocalRetentionTTLSeconds *int              `json:"local_retention_ttl_seconds"`
	AllowClientOptOut        *bool             `json:"allow_client_opt_out"`
}

func (c createRequest) settings(projectID *string) capture.Settings {
	return capture.Settings{
		ProjectID: projectID, Route: c.Route, SinkID: c.SinkID, SampleRatio: c.SampleRatio, Include: c.Include,
		Redact: ptr.NonNil(c.Redact), KeyIDs: ptr.NonNil(c.KeyIDs), EndUsers: ptr.NonNil(c.EndUsers), MaxBytes: c.MaxBytes,
		Enabled: c.Enabled == nil || *c.Enabled, ExpiresAt: c.ExpiresAt,
		LocalRetentionEnabled: c.LocalRetentionEnabled, LocalRetentionTTLSeconds: c.LocalRetentionTTLSeconds,
		AllowClientOptOut: c.AllowClientOptOut == nil || *c.AllowClientOptOut,
	}
}

type updateRequest struct {
	SinkID                   *string                      `json:"sink"`
	SampleRatio              *string                      `json:"sample_ratio"`
	Include                  []capture.Include            `json:"include"`
	Redact                   redactNames                  `json:"redact"`
	KeyIDs                   []string                     `json:"key_ids"`
	EndUsers                 []string                     `json:"end_user_digests"`
	MaxBytes                 *int                         `json:"max_bytes"`
	Enabled                  *bool                        `json:"enabled"`
	ExpiresAt                nullable.Nullable[time.Time] `json:"expires_at,omitempty"`
	LocalRetentionEnabled    *bool                        `json:"local_retention_enabled"`
	LocalRetentionTTLSeconds nullable.Nullable[int]       `json:"local_retention_ttl_seconds,omitempty"`
	AllowClientOptOut        *bool                        `json:"allow_client_opt_out"`
}

func (u updateRequest) apply(s capture.Settings) capture.Settings {
	localEnabled := ptr.Or(u.LocalRetentionEnabled, s.LocalRetentionEnabled)
	localTTL := u.localRetentionTTL(s.LocalRetentionTTLSeconds)
	if !localEnabled && u.LocalRetentionEnabled != nil && !u.LocalRetentionTTLSeconds.IsSpecified() {
		localTTL = nil
	}
	return capture.Settings{
		ProjectID: s.ProjectID, Route: s.Route, SinkID: ptr.Or(u.SinkID, s.SinkID), SampleRatio: ptr.Or(u.SampleRatio, s.SampleRatio),
		Include: patched(u.Include, s.Include), Redact: patched([]string(u.Redact), s.Redact), KeyIDs: patched(u.KeyIDs, s.KeyIDs),
		EndUsers: patched(u.EndUsers, s.EndUsers), MaxBytes: ptr.Or(u.MaxBytes, s.MaxBytes), Enabled: ptr.Or(u.Enabled, s.Enabled),
		ExpiresAt: u.expiry(s.ExpiresAt), LocalRetentionEnabled: localEnabled, LocalRetentionTTLSeconds: localTTL,
		AllowClientOptOut: ptr.Or(u.AllowClientOptOut, s.AllowClientOptOut),
	}
}

func (u updateRequest) localRetentionTTL(current *int) *int {
	if !u.LocalRetentionTTLSeconds.IsSpecified() {
		return current
	}
	ttl, err := u.LocalRetentionTTLSeconds.Get()
	if err != nil {
		return nil
	}
	return &ttl
}

func (u updateRequest) expiry(current *time.Time) *time.Time {
	if !u.ExpiresAt.IsSpecified() {
		return current
	}
	at, err := u.ExpiresAt.Get()
	if err != nil {
		return nil
	}
	return &at
}

func (u updateRequest) disablesOnly() bool {
	return u.Enabled != nil && !*u.Enabled && u.SinkID == nil && u.SampleRatio == nil && u.Include == nil &&
		u.Redact == nil && u.KeyIDs == nil && u.EndUsers == nil && u.MaxBytes == nil && !u.ExpiresAt.IsSpecified() &&
		u.LocalRetentionEnabled == nil && !u.LocalRetentionTTLSeconds.IsSpecified() && u.AllowClientOptOut == nil
}

type resolved struct {
	project   *string
	sink      string
	detectors *string
}

func (a *API) sinks(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	rows, err := a.server.Pool.Query(r.Context(), sinkOptionsSQL)
	if err != nil {
		return httpkit.Reply{}, err
	}
	options, err := pgx.CollectRows(rows, pgx.RowToStructByPos[sinkOption])
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(map[string][]sinkOption{"items": options}), nil
}

func readConfiguration(ctx context.Context, q database.Queryer, query string) (configuration, error) {
	var c configuration
	err := q.QueryRow(ctx, query).Scan(&c.Enabled, &c.ETag)
	return c, err
}

func (a *API) configuration(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	c, err := readConfiguration(r.Context(), a.server.Pool, configurationSQL)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(c, c.ETag), nil
}

func (a *API) updateConfiguration(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input struct {
		Enabled *bool `json:"enabled"`
	}
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if input.Enabled == nil {
		return httpkit.Reply{}, problem.Invalid("enabled", "Send whether capture is enabled.")
	}
	return access.Transact(a.server, r, access.Change("capture_configuration", ""), func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		if err := p.Authorize(authz.Access); err != nil {
			return struct{}{}, err
		}
		current, err := readConfiguration(r.Context(), tx, lockConfigurationSQL)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, httpkit.Match(r, current.ETag)
	}, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		next := configuration{Enabled: *input.Enabled, ETag: ids.New()}
		if _, err := tx.Exec(r.Context(), updateConfigurationSQL, next.Enabled, next.ETag, p.UserID()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(next, next.ETag), access.Event{Action: "capture_configuration.update", Resource: "capture_configuration", ID: "singleton", Project: nil}, nil
	})
}

func (a *API) list(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := a.server.Pool.Query(r.Context(), listPoliciesSQL, page.Before, p.AllProjects, p.ProjectIDs(), page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	policies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (capture.Policy, error) {
		var raw []byte
		if err := row.Scan(&raw); err != nil {
			return capture.Policy{}, err
		}
		return decodePolicy(raw)
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(policies, page, func(p capture.Policy) string { return p.ID }), nil
}

func (a *API) detail(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "capture_policy_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	policy, err := readPolicy(r.Context(), a.server.Pool, getPolicySQL, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(policy.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(policy, policy.ETag), nil
}

func (a *API) create(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input createRequest
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	projectID, err := ids.ParseProject(input.ProjectID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	settings := input.settings(projectID)
	return access.Mutate(a.server, r, access.Create("capture_policies", projectID, ptr.Value(settings.Route)).And(access.Change("capture_policy_limit", "")), input, func(tx pgx.Tx, p authz.Principal) (resolved, error) {
		if err := destinationadmin.RequireScope(r.Context(), a.server, tx, p, projectID); err != nil {
			return resolved{}, err
		}
		return admit(r.Context(), tx, settings)
	}, func(tx pgx.Tx, p authz.Principal, scope resolved) (httpkit.Reply, access.Event, error) {
		pins, err := pinFor(r.Context(), tx, scope, settings.Redact)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var count int64
		if err := tx.QueryRow(r.Context(), countPoliciesSQL).Scan(&count); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if count >= maxPolicies {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("capture_policies", "This installation already has 1000 capture policies.")
		}
		id := ids.New()
		if _, err := tx.Exec(r.Context(), createPolicySQL, id, scope.project, settings.Route, scope.sink, settings.SampleRatio, settings.Include,
			settings.Redact, settings.MaxBytes, settings.Enabled, ids.New(), p.UserID(), settings.KeyIDs, settings.EndUsers, settings.ExpiresAt,
			settings.LocalRetentionEnabled, settings.LocalRetentionTTLSeconds, settings.AllowClientOptOut); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := capture.StorePins(r.Context(), tx, id, pins); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		policy, err := readPolicy(r.Context(), tx, getPolicySQL, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusCreated, ETag: policy.ETag, Location: "/api/v1/observability/capture-policies/" + id, Body: policy},
			access.Event{Action: "capture_policy.create", Resource: "capture_policy", ID: id, Project: scope.project}, nil
	})
}

func (a *API) update(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "capture_policy_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input updateRequest
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.ProjectRow("capture_policies", id), func(tx pgx.Tx, p authz.Principal) (capture.Policy, error) {
		return a.lock(r, tx, p, id)
	}, func(tx pgx.Tx, p authz.Principal, current capture.Policy) (httpkit.Reply, access.Event, error) {
		settings := input.apply(current.Settings)
		sink, err := revise(r.Context(), tx, input, current, settings)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := tx.Exec(r.Context(), updatePolicySQL, current.ID, sink, settings.SampleRatio, settings.Include, settings.Redact,
			settings.MaxBytes, settings.Enabled, ids.New(), settings.KeyIDs, settings.EndUsers, settings.ExpiresAt,
			settings.LocalRetentionEnabled, settings.LocalRetentionTTLSeconds, settings.AllowClientOptOut); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		policy, err := readPolicy(r.Context(), tx, getPolicySQL, current.ID)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := auditExpiry(r, tx, p, current, policy); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(policy, policy.ETag), access.Event{Action: "capture_policy.update", Resource: "capture_policy", ID: current.ID, Project: current.ProjectID}, nil
	})
}

func auditExpiry(r *http.Request, tx pgx.Tx, p authz.Principal, before, after capture.Policy) error {
	if sameDeadline(before.ExpiresAt, after.ExpiresAt) {
		return nil
	}
	return access.AuditForProject(r.Context(), tx, r, p.Actor(), "capture_policy.expiry.update", "capture_policy", after.ID, "success", after.ProjectID)
}

func sameDeadline(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func revise(ctx context.Context, tx pgx.Tx, input updateRequest, current capture.Policy, settings capture.Settings) (string, error) {
	if input.disablesOnly() {
		return current.SinkID, nil
	}
	scope, err := admit(ctx, tx, settings)
	if err != nil {
		return "", err
	}
	if input.Redact == nil {
		return scope.sink, nil
	}
	pins, err := pinFor(ctx, tx, scope, settings.Redact)
	if err != nil {
		return "", err
	}
	return scope.sink, capture.StorePins(ctx, tx, current.ID, pins)
}

func (a *API) delete(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "capture_policy_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.ProjectRow("capture_policies", id), func(tx pgx.Tx, p authz.Principal) (capture.Policy, error) {
		return a.lock(r, tx, p, id)
	}, func(tx pgx.Tx, _ authz.Principal, current capture.Policy) (httpkit.Reply, access.Event, error) {
		if _, err := tx.Exec(r.Context(), deletePolicySQL, current.ID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{Action: "capture_policy.delete", Resource: "capture_policy", ID: current.ID, Project: current.ProjectID}, nil
	})
}

func (a *API) lock(r *http.Request, tx pgx.Tx, p authz.Principal, id string) (capture.Policy, error) {
	current, err := readPolicy(r.Context(), tx, lockPolicySQL, id)
	if err != nil {
		return capture.Policy{}, err
	}
	if err := p.Project(current.ProjectID, authz.View); err != nil {
		return capture.Policy{}, err
	}
	if err := destinationadmin.RequireScope(r.Context(), a.server, tx, p, current.ProjectID); err != nil {
		return capture.Policy{}, err
	}
	return current, httpkit.Match(r, current.ETag)
}

func readPolicy(ctx context.Context, q database.Queryer, query, id string) (capture.Policy, error) {
	var raw []byte
	if err := q.QueryRow(ctx, query, id).Scan(&raw); err != nil {
		return capture.Policy{}, database.NotFoundOr(err)
	}
	return decodePolicy(raw)
}

func decodePolicy(raw []byte) (capture.Policy, error) {
	var p capture.Policy
	err := json.Unmarshal(raw, &p)
	return p, err
}

func admit(ctx context.Context, q database.Queryer, s capture.Settings) (resolved, error) {
	var enabled configuration
	if err := q.QueryRow(ctx, configurationSQL).Scan(&enabled.Enabled, &enabled.ETag); err != nil {
		return resolved{}, err
	}
	if !enabled.Enabled {
		return resolved{}, problem.Invalid("capture", "Enable payload capture before managing capture policies.")
	}
	if err := s.Validate(); err != nil {
		return resolved{}, err
	}
	return check(ctx, q, s)
}

func check(ctx context.Context, q database.Queryer, s capture.Settings) (resolved, error) {
	if s.SinkID == "" {
		return resolved{}, problem.Invalid("sink", "capture requires an installation-owned sink")
	}
	sink, err := ids.Parse(s.SinkID)
	if err != nil {
		return resolved{}, problem.Invalid("sink", "sink must be a valid UUID")
	}
	if err := checkSink(ctx, q, sink); err != nil {
		return resolved{}, err
	}
	routeProject, err := checkRoute(ctx, q, s.Route, s.ProjectID)
	if err != nil {
		return resolved{}, err
	}
	if err := checkKeys(ctx, q, s.KeyIDs, s.ProjectID); err != nil {
		return resolved{}, err
	}
	if s.ProjectID != nil {
		return resolved{project: s.ProjectID, sink: sink, detectors: s.ProjectID}, nil
	}
	return resolved{sink: sink, detectors: routeProject}, nil
}

func checkSink(ctx context.Context, q database.Queryer, sink string) error {
	var owned, capturable bool
	err := q.QueryRow(ctx, sinkScopeSQL, sink).Scan(&owned, &capturable)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !owned {
		return problem.Invalid("sink", "capture requires an installation-owned enabled sink")
	}
	if err != nil {
		return err
	}
	if !capturable {
		return problem.Invalid("sink", "capture requires a json, jsonl or otlp sink")
	}
	return nil
}

func checkRoute(ctx context.Context, q database.Queryer, route, project *string) (*string, error) {
	if route == nil {
		return nil, nil
	}
	routeProject, err := destination.RouteProject(ctx, q, *route)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, problem.Invalid("route_slug", "the policy route does not exist")
	}
	if err != nil {
		return nil, err
	}
	if project != nil && routeProject != nil && *routeProject != *project {
		return nil, problem.Invalid("route_slug", "the policy route must belong to the policy project")
	}
	return routeProject, nil
}

func checkKeys(ctx context.Context, q database.Queryer, keys []string, project *string) error {
	if len(keys) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, keyProjectsSQL, keys)
	if err != nil {
		return err
	}
	owners, err := pgx.CollectRows(rows, pgx.RowToStructByPos[keyOwner])
	if err != nil {
		return err
	}
	for _, key := range keys {
		i := slices.IndexFunc(owners, func(o keyOwner) bool { return o.ID == key })
		if i < 0 {
			return problem.Invalid("key_ids", fmt.Sprintf("key %s does not exist", key))
		}
		if project != nil && (owners[i].Project == nil || *owners[i].Project != *project) {
			return problem.Invalid("key_ids", fmt.Sprintf("key %s does not belong to the policy project", key))
		}
	}
	return nil
}

type keyOwner struct {
	ID      string
	Project *string
}

func pinFor(ctx context.Context, q database.Queryer, scope resolved, names []string) ([]capture.Redactor, error) {
	if len(names) == 0 {
		return []capture.Redactor{}, nil
	}
	if scope.detectors == nil {
		return nil, problem.Invalid("redact", "redactors require a project-scoped policy or route")
	}
	return capture.Pin(ctx, q, *scope.detectors, names)
}

func patched[T any](patch, current []T) []T {
	if patch == nil {
		return current
	}
	return patch
}
