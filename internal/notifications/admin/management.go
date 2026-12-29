package admin

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type API struct {
	access  *access.Server
	egress  egress.Policy
	sender  *notifications.Sender
	secrets secrets.SecretStore
}

func NewAPI(auth *access.Server, policy egress.Policy, store secrets.SecretStore) *API {
	return NewAPIWithSender(auth, policy, notifications.NewSender(policy), store)
}

func NewAPIWithSender(auth *access.Server, policy egress.Policy, sender *notifications.Sender, store secrets.SecretStore) *API {
	return &API{access: auth, egress: policy, sender: sender, secrets: store}
}

func (s *API) Register(mux *http.ServeMux) {
	for pattern, handler := range map[string]access.Handler{
		"GET /api/v1/notifications/alerts":                                        s.listAlertFindings,
		"GET /api/v1/notifications/alerts/count":                                  s.countOpenAlertFindings,
		"GET /api/v1/notifications/alerts/{alert_finding_id}":                     s.get(alertFindings),
		"PATCH /api/v1/notifications/alerts/{alert_finding_id}":                   s.updateAlertFinding,
		"GET /api/v1/notifications/destinations":                                  s.listDestinations,
		"POST /api/v1/notifications/destinations":                                 s.createNotificationDestination,
		"GET /api/v1/notifications/destinations/{notification_destination_id}":    s.get(destinations),
		"PATCH /api/v1/notifications/destinations/{notification_destination_id}":  s.updateNotificationDestination,
		"DELETE /api/v1/notifications/destinations/{notification_destination_id}": s.delete(destinations),
		"GET /api/v1/notifications/rules":                                         s.listRules,
		"POST /api/v1/notifications/rules":                                        s.createNotificationRule,
		"GET /api/v1/notifications/rules/{notification_rule_id}":                  s.get(rules),
		"PATCH /api/v1/notifications/rules/{notification_rule_id}":                s.updateNotificationRule,
		"DELETE /api/v1/notifications/rules/{notification_rule_id}":               s.delete(rules),
		"GET /api/v1/notifications/deliveries":                                    s.notificationDeliveries,
	} {
		s.access.Route(mux, pattern, handler)
	}
	s.access.Route(mux, "POST /api/v1/notifications/destinations/{notification_destination_id}/tests/{action_id}", s.sendTest, access.Deadline(testClaimLifetime))
	s.access.Route(mux, "GET /api/v1/notifications/destinations/{notification_destination_id}/tests/{action_id}", s.testStatus)
}

func notificationOperation(projectID *string) authz.Operation {
	if projectID == nil {
		return authz.Settings
	}
	return authz.Keys
}

func listNotifications[T any](r *http.Request, db database.Queryer, p authz.Principal, query string, id func(T) string) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := database.QueryRows[T](r.Context(), db, query, page.Before, p.AllProjects, p.ProjectIDs(), page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, id), nil
}

func (s *API) get(res resource) access.Handler {
	return func(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
		id, err := httpkit.IDParam(r, res.parameter)
		if err != nil {
			return httpkit.Reply{}, err
		}
		found, err := res.find(r.Context(), s.access.Pool, id)
		if err != nil {
			return httpkit.Reply{}, err
		}
		if err := p.Project(found.projectID, authz.View); err != nil {
			return httpkit.Reply{}, err
		}
		return httpkit.Detail(found.body, found.etag), nil
	}
}

type creation[T any] struct {
	plan        access.WritePlan
	projectID   *string
	fingerprint any
	parse       func(projectID *string) (T, error)
	insert      func(tx pgx.Tx, p authz.Principal, projectID *string, target T, id, etag string) error
}

func create[T any](s *API, r *http.Request, res resource, c creation[T]) (httpkit.Reply, error) {
	return access.Mutate(s.access, r, c.plan, c.fingerprint, func(tx pgx.Tx, p authz.Principal) (*string, error) {
		if err := p.Authorize(notificationOperation(c.projectID)); err != nil {
			return nil, err
		}
		projectID, err := ids.ParseOptional(c.projectID)
		if err != nil {
			return nil, err
		}
		return projectID, s.access.RequireProject(r.Context(), tx, p, projectID)
	}, func(tx pgx.Tx, p authz.Principal, projectID *string) (httpkit.Reply, access.Event, error) {
		target, err := c.parse(projectID)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		id, etag := ids.New(), ids.New()
		if err := c.insert(tx, p, projectID, target, id, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		created, err := res.find(r.Context(), tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusCreated, ETag: created.etag, Location: res.path + id, Body: created.body},
			access.Event{Action: res.kind + ".create", Resource: res.kind, ID: id}, nil
	})
}

func (s *API) update(r *http.Request, res resource, replayPatch map[string]json.RawMessage, apply func(tx pgx.Tx, current document, etag string) error) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, res.parameter)
	if err != nil {
		return httpkit.Reply{}, err
	}
	lock := func(tx pgx.Tx, p authz.Principal) (revision, error) {
		return res.lockForChange(r.Context(), tx, p, id)
	}
	change := func(tx pgx.Tx, _ authz.Principal, locked revision) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, locked.etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		current, err := res.find(r.Context(), tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := apply(tx, current, ids.New()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		updated, err := res.find(r.Context(), tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(updated.body, updated.etag), access.Event{Action: res.kind + ".update", Resource: res.kind, ID: id, Project: locked.projectID}, nil
	}
	if replayPatch != nil {
		return access.Mutate(s.access, r, access.ProjectRow(res.table, id), replayPatch, lock, change)
	}
	return access.Transact(s.access, r, access.ProjectRow(res.table, id), lock, change)
}

func (s *API) delete(res resource) access.Handler {
	return func(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
		id, err := httpkit.IDParam(r, res.parameter)
		if err != nil {
			return httpkit.Reply{}, err
		}
		return access.Remove(s.access, r, access.ProjectRow(res.table, id), map[string]string{res.parameter: id}, func(tx pgx.Tx, p authz.Principal) (revision, error) {
			return res.lockForChange(r.Context(), tx, p, id)
		}, func(tx pgx.Tx, _ authz.Principal, locked revision) (httpkit.Reply, access.Event, error) {
			if err := httpkit.Match(r, locked.etag); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			if err := removalError(res.kind, res.remove(r.Context(), tx, id)); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			return httpkit.Reply{Status: http.StatusNoContent},
				access.Event{Action: res.kind + ".delete", Resource: res.kind, ID: id, Project: locked.projectID}, nil
		})
	}
}

func decodePatch[V any](r *http.Request, subject, unknownField string, known map[string]V) (map[string]json.RawMessage, error) {
	var patch map[string]json.RawMessage
	if err := httpkit.Decode(r, &patch); err != nil {
		return nil, err
	}
	if len(patch) == 0 {
		return nil, problem.Invalid(subject, "Send at least one field to update.")
	}
	for field := range patch {
		if _, ok := known[field]; !ok {
			return nil, problem.Invalid(field, unknownField)
		}
	}
	return patch, nil
}

func removalError(kind string, err error) error {
	if database.IsForeignKeyViolation(err) {
		return problem.Fail(http.StatusConflict, kind+"_in_use", "The resource still has dependent resources or retained history.")
	}
	return err
}

const nameLimit = 100

type resource struct {
	table                 database.Resource
	parameter, kind, path string
	documentsSQL, lockSQL string
	remove                func(context.Context, pgx.Tx, string) error
}

type revision struct {
	etag      string
	projectID *string
}

type document struct {
	revision
	id   string
	body json.RawMessage
}

func (res resource) find(ctx context.Context, q database.Queryer, id string) (document, error) {
	var found document
	err := q.QueryRow(ctx, "SELECT id::text,document,etag::text,project_id::text FROM ("+res.documentsSQL+") documents WHERE id=$1", id).
		Scan(&found.id, &found.body, &found.etag, &found.projectID)
	return found, err
}

func (res resource) lockForChange(ctx context.Context, tx pgx.Tx, p authz.Principal, id string) (revision, error) {
	var locked revision
	if err := tx.QueryRow(ctx, res.lockSQL, id).Scan(&locked.etag, &locked.projectID); err != nil {
		return revision{}, err
	}
	return locked, authorizeChange(p, locked.projectID)
}

func authorizeChange(p authz.Principal, projectID *string) error {
	if err := p.Project(projectID, authz.View); err != nil {
		return err
	}
	if err := p.Authorize(notificationOperation(projectID)); err != nil {
		return err
	}
	return p.Project(projectID, authz.Change)
}
