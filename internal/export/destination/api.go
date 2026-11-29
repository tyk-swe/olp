package destination

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/usage/retention"
)

const maxSinks = 1000

type API struct {
	server *access.Server
	egress *egress.Policy
}

func NewAPI(server *access.Server, policy *egress.Policy) *API {
	return &API{server: server, egress: policy}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/observability/sinks", a.list)
	a.server.Route(mux, "POST /api/v1/observability/sinks", a.create)
	a.server.Route(mux, "GET /api/v1/observability/sinks/{export_sink_id}", a.detail)
	a.server.Route(mux, "PATCH /api/v1/observability/sinks/{export_sink_id}", a.update)
	a.server.Route(mux, "DELETE /api/v1/observability/sinks/{export_sink_id}", a.delete)
	a.server.Route(mux, "GET /api/v1/observability/sinks/{export_sink_id}/gaps", a.gaps)
	a.server.Route(mux, "GET /api/v1/observability/sinks/{export_sink_id}/metering-deliveries/{attempt_id}", a.meteringDelivery)
}

func RequireScope(ctx context.Context, server *access.Server, q database.Queryer, p authz.Principal, projectID *string) error {
	if projectID == nil {
		return p.Authorize(authz.Settings)
	}
	if err := p.Authorize(authz.Keys); err != nil {
		return err
	}
	return server.RequireProject(ctx, q, p, projectID)
}

func (a *API) list(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := listSinks(r.Context(), a.server.Pool, page, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item listed) string { return item.id }), nil
}

func (l listed) MarshalJSON() ([]byte, error) { return l.body, nil }

func (a *API) detail(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "export_sink_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	body, etag, projectID, err := readSink(r.Context(), a.server.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(projectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(body, etag), nil
}

type createRequest struct {
	ProjectID   *string         `json:"project_id"`
	Name        string          `json:"name"`
	Type        Type            `json:"type"`
	Destination string          `json:"destination"`
	Streams     []Stream        `json:"streams"`
	Format      Format          `json:"format"`
	Filter      json.RawMessage `json:"filter"`
	Settings    json.RawMessage `json:"settings"`
	Credential  json.RawMessage `json:"credential"`
	Enabled     *bool           `json:"enabled"`
}

type sinkValues struct {
	name     string
	filter   Filter
	settings []byte
	enabled  bool
}

func (a *API) create(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	ctx := r.Context()
	var input createRequest
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	projectID, err := ids.ParseProject(input.ProjectID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, input, func(tx pgx.Tx, p authz.Principal) (sinkValues, error) {
		if err := RequireScope(ctx, a.server, tx, p, projectID); err != nil {
			return sinkValues{}, err
		}
		filter, err := a.filter(ctx, tx, input.Filter, projectID)
		if err != nil {
			return sinkValues{}, err
		}
		k, err := lookup(input.Type, input.Format)
		if err != nil {
			return sinkValues{}, err
		}
		name := strings.TrimSpace(input.Name)
		if err := checkName(name); err != nil {
			return sinkValues{}, err
		}
		if err := checkStreams(k, input.Streams); err != nil {
			return sinkValues{}, err
		}
		if err := a.checkTarget(k, input.Destination, filter); err != nil {
			return sinkValues{}, err
		}
		spec, err := k.parse(input.Type, input.Settings)
		if err != nil {
			return sinkValues{}, err
		}
		if err := checkSpec(ctx, tx, spec, nil, projectID); err != nil {
			return sinkValues{}, err
		}
		enabled := input.Enabled == nil || *input.Enabled
		if err := checkCredential(spec, input.Credential, enabled, present(input.Credential)); err != nil {
			return sinkValues{}, err
		}
		settings, err := json.Marshal(spec)
		if err != nil {
			return sinkValues{}, err
		}
		return sinkValues{name: name, filter: filter, settings: settings, enabled: enabled}, nil
	}, func(tx pgx.Tx, p authz.Principal, values sinkValues) (httpkit.Reply, access.Event, error) {
		var count int64
		if err := tx.QueryRow(ctx, countSinksSQL).Scan(&count); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if count >= maxSinks {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("sinks", fmt.Sprintf("This installation already has %d export sinks.", maxSinks))
		}
		id, etag := ids.New(), ids.New()
		if _, err := tx.Exec(ctx, createSinkSQL, id, values.name, projectID, input.Type, input.Destination, input.Streams, input.Format, values.filter, values.settings, values.enabled, etag, p.UserID()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := a.replaceCredential(ctx, tx, id, nil, input.Credential); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		body, _, _, err := readSink(ctx, tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result := httpkit.Reply{Status: http.StatusCreated, ETag: etag, Location: "/api/v1/observability/sinks/" + id, Body: body}
		return result, access.Event{Action: "export_sink.create", Resource: "export_sink", ID: id, Project: projectID}, nil
	})
}

type updateRequest struct {
	Name        *string         `json:"name"`
	Destination *string         `json:"destination"`
	Filter      json.RawMessage `json:"filter"`
	Settings    json.RawMessage `json:"settings"`
	Credential  json.RawMessage `json:"credential"`
	Enabled     *bool           `json:"enabled"`
}

func (a *API) update(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "export_sink_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	var input updateRequest
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		current, err := lockSink(ctx, tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := RequireScope(ctx, a.server, tx, p, current.ProjectID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		k, err := lookup(current.Type, current.Format)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		previous, err := k.parse(current.Type, current.Settings)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		filter, err := a.updatedFilter(ctx, tx, input.Filter, current)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		name := strings.TrimSpace(ptr.Or(input.Name, current.Name))
		destination := ptr.Or(input.Destination, current.Destination)
		enabled := ptr.Or(input.Enabled, current.Enabled)
		spec, err := a.updatedSpec(ctx, tx, k, input.Settings, previous, current)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := checkName(name); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := a.checkTarget(k, destination, filter); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if destination != current.Destination && current.CredentialID != nil && input.Credential == nil {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("credential", "changing the destination requires a replacement credential or null")
		}
		configured := present(input.Credential) || input.Credential == nil && current.CredentialID != nil
		if err := checkCredential(spec, input.Credential, enabled, configured); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		settings, err := json.Marshal(spec)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		etag := ids.New()
		if _, err := tx.Exec(ctx, updateSinkSQL, current.ID, name, destination, filter, enabled, etag, settings); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if input.Credential != nil {
			if err := a.replaceCredential(ctx, tx, current.ID, current.CredentialID, input.Credential); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		body, _, _, err := readSink(ctx, tx, current.ID)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(body, etag), access.Event{Action: "export_sink.update", Resource: "export_sink", ID: current.ID, Project: current.ProjectID}, nil
	})
}

func (a *API) delete(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "export_sink_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	return access.Transact(a.server, r, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		current, err := lockSink(ctx, tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := RequireScope(ctx, a.server, tx, p, current.ProjectID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := tx.Exec(ctx, deleteSinkSQL, current.ID); err != nil {
			var constraint *pgconn.PgError
			if errors.As(err, &constraint) && constraint.Code == "23503" {
				return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "sink_in_use", "Remove or repoint capture policies before deleting this sink.")
			}
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := deleteCredential(ctx, tx, current.CredentialID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{Action: "export_sink.delete", Resource: "export_sink", ID: current.ID, Project: current.ProjectID}, nil
	})
}

func (a *API) gaps(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "export_sink_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	gaps, err := listGaps(r.Context(), a.server.Pool, id, page, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(gaps, page, func(g Gap) string { return g.ID }), nil
}

func checkName(name string) error {
	if name == "" || len(name) > 100 {
		return problem.Invalid("name", "name must be from 1 to 100 characters")
	}
	return nil
}

func (a *API) checkTarget(k kind, destination string, filter Filter) error {
	if k.only == FOCUSStream && filter.Outcome != nil {
		return problem.Invalid("filter.outcome", "focus datasets do not filter by outcome")
	}
	if destination == "" || len(destination) > 2048 {
		return problem.Invalid("destination", "destination must be from 1 to 2048 characters")
	}
	u, err := url.Parse(destination)
	if err != nil || !a.allowsScheme(u) || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return problem.Invalid("destination", "destination must be an HTTPS URL without credentials, query or fragment")
	}
	if _, err := a.egress.ValidateEndpoint(destination); err != nil {
		return problem.Invalid("destination", "the egress policy refuses this destination")
	}
	if raw, err := json.Marshal(filter); err != nil || len(raw) > 4096 {
		return problem.Invalid("filter", "filter must be an object of at most 4096 bytes")
	}
	return nil
}

func (a *API) allowsScheme(u *url.URL) bool {
	return u.Scheme == "https" || u.Scheme == "http" && slices.Contains(a.egress.PlainHTTPHosts, u.Hostname())
}

func (a *API) filter(ctx context.Context, q database.Queryer, raw json.RawMessage, sinkProject *string) (Filter, error) {
	if !present(raw) {
		return Filter{}, nil
	}
	var input Filter
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF {
		return Filter{}, problem.Invalid("filter", "filter must be an object with project, route and outcome fields")
	}
	project, err := filterProject(ctx, q, input.Project, sinkProject)
	if err != nil {
		return Filter{}, err
	}
	if err := filterRoute(ctx, q, input.Route, sinkProject); err != nil {
		return Filter{}, err
	}
	if input.Outcome != nil && *input.Outcome != "success" && *input.Outcome != "failure" {
		return Filter{}, problem.Invalid("filter.outcome", "outcome must be success or failure")
	}
	return Filter{Project: project, Route: input.Route, Outcome: input.Outcome}, nil
}

func (a *API) updatedFilter(ctx context.Context, q database.Queryer, raw json.RawMessage, current stored) (Filter, error) {
	if raw == nil {
		return current.Filter, nil
	}
	return a.filter(ctx, q, raw, current.ProjectID)
}

func filterProject(ctx context.Context, q database.Queryer, raw, sinkProject *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	project, err := ids.Parse(*raw)
	if err != nil {
		return nil, problem.Invalid("filter.project", "the filtered project must be a valid UUID")
	}
	exists, err := ProjectExists(ctx, q, project)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, problem.Invalid("filter.project", "the filtered project does not exist")
	}
	if sinkProject != nil && project != *sinkProject {
		return nil, problem.Invalid("filter.project", "a project sink may only filter its own project")
	}
	return &project, nil
}

func filterRoute(ctx context.Context, q database.Queryer, route, sinkProject *string) error {
	if route == nil {
		return nil
	}
	routeProject, err := RouteProject(ctx, q, *route)
	if errors.Is(err, pgx.ErrNoRows) {
		return problem.Invalid("filter.route", "the filtered route does not exist")
	}
	if err != nil {
		return err
	}
	if sinkProject != nil && routeProject != nil && *routeProject != *sinkProject {
		return problem.Invalid("filter.route", "a project sink may only filter routes of its own project")
	}
	return nil
}

func (a *API) updatedSpec(ctx context.Context, q database.Queryer, k kind, raw json.RawMessage, previous Spec, current stored) (Spec, error) {
	if raw == nil {
		return previous, nil
	}
	spec, err := k.parse(current.Type, raw)
	if err != nil {
		return nil, err
	}
	focus, isFOCUS := spec.(FOCUS)
	prior, _ := previous.(FOCUS)
	if isFOCUS && focus.CostBasis != prior.CostBasis {
		return nil, problem.Invalid("settings.cost_basis", "cost_basis is immutable on a focus sink")
	}
	return spec, checkSpec(ctx, q, spec, previous, current.ProjectID)
}

func checkSpec(ctx context.Context, q database.Queryer, spec, previous Spec, projectID *string) error {
	switch s := spec.(type) {
	case StripeMeter:
		return checkCustomers(ctx, q, s, projectID)
	case FOCUS:
		return checkStart(ctx, q, s, previous)
	}
	return nil
}

func checkCustomers(ctx context.Context, q database.Queryer, spec StripeMeter, projectID *string) error {
	projects := slices.Collect(maps.Keys(spec.Customers))
	if projectID != nil && slices.ContainsFunc(projects, func(project string) bool { return project != *projectID }) {
		return problem.Invalid("settings.customers", "a project sink maps only its own project")
	}
	var missing string
	err := q.QueryRow(ctx, missingProjectSQL, projects).Scan(&missing)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return problem.Invalid("settings.customers", fmt.Sprintf("customers names project %s which does not exist", missing))
}

func checkStart(ctx context.Context, q database.Queryer, spec FOCUS, previous Spec) error {
	start, err := spec.Start()
	if err != nil || start == nil {
		return err
	}
	if prior, ok := previous.(FOCUS); ok && prior.StartDate != nil && *prior.StartDate == *spec.StartDate {
		return nil
	}
	days, err := retention.RetentionDays(ctx, q)
	if err != nil {
		return err
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	earliest := today.AddDate(0, 0, -min(90, days-1))
	if start.Before(earliest) || start.After(today) {
		return problem.Invalid("settings.start_date", "start_date must be a YYYY-MM-DD date within the retained window")
	}
	return nil
}

func checkCredential(spec Spec, raw json.RawMessage, enabled, configured bool) error {
	if present(raw) {
		if err := CheckCredential(spec, raw); err != nil {
			return problem.Invalid("credential", err.Error())
		}
	}
	if _, ok := spec.(StripeMeter); ok && enabled && !configured {
		return problem.Invalid("credential", "an enabled stripe_meter sink requires a credential")
	}
	return nil
}

func (a *API) replaceCredential(ctx context.Context, tx pgx.Tx, sinkID string, previous *string, raw json.RawMessage) error {
	next, err := a.storeCredential(ctx, tx, raw)
	if err != nil {
		return err
	}
	if next != nil || previous != nil {
		if _, err := tx.Exec(ctx, setCredentialSQL, sinkID, next); err != nil {
			return err
		}
	}
	return deleteCredential(ctx, tx, previous)
}

func deleteCredential(ctx context.Context, tx pgx.Tx, id *string) error {
	if id == nil {
		return nil
	}
	return secrets.Delete(ctx, tx, secrets.SinkCredential, *id)
}

func (a *API) storeCredential(ctx context.Context, tx pgx.Tx, raw json.RawMessage) (*string, error) {
	if !present(raw) {
		return nil, nil
	}
	id := ids.New()
	return &id, a.server.Keys.Store(ctx, tx, a.server.Installation, id, secrets.SinkCredential, raw, nil)
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}
