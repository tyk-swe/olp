package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/usage/retention"
)

func checkName(name string) error {
	if name == "" || len(name) > 100 {
		return problem.Invalid("name", "name must be from 1 to 100 characters")
	}
	return nil
}

func (a *API) checkTarget(k destination.Kind, target string, filter destination.Filter) error {
	if k.Only == destination.FOCUSStream && filter.Outcome != nil {
		return problem.Invalid("filter.outcome", "focus datasets do not filter by outcome")
	}
	if target == "" || len(target) > 2048 {
		return problem.Invalid("destination", "destination must be from 1 to 2048 characters")
	}
	u, err := url.Parse(target)
	if err != nil || !a.allowsScheme(u) || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return problem.Invalid("destination", "destination must be an HTTPS URL without credentials, query or fragment")
	}
	if _, err := a.egress.ValidateEndpoint(target); err != nil {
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

func (a *API) filter(ctx context.Context, q database.Queryer, raw json.RawMessage, sinkProject *string) (destination.Filter, error) {
	if !present(raw) {
		return destination.Filter{}, nil
	}
	var input destination.Filter
	if err := oif.DecodeStrict(raw, &input); err != nil {
		return destination.Filter{}, problem.Invalid("filter", "filter must be an object with project, route and outcome fields")
	}
	project, err := filterProject(ctx, q, input.Project, sinkProject)
	if err != nil {
		return destination.Filter{}, err
	}
	if err := filterRoute(ctx, q, input.Route, sinkProject); err != nil {
		return destination.Filter{}, err
	}
	if input.Outcome != nil && *input.Outcome != "success" && *input.Outcome != "failure" {
		return destination.Filter{}, problem.Invalid("filter.outcome", "outcome must be success or failure")
	}
	return destination.Filter{Project: project, Route: input.Route, Outcome: input.Outcome}, nil
}

func (a *API) updatedFilter(ctx context.Context, q database.Queryer, raw json.RawMessage, current stored) (destination.Filter, error) {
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
	exists, err := projectExists(ctx, q, project)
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
	routeProject, err := destination.RouteProject(ctx, q, *route)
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

func (a *API) updatedSpec(ctx context.Context, q database.Queryer, k destination.Kind, raw json.RawMessage, previous destination.Spec, current stored) (destination.Spec, error) {
	if raw == nil {
		return previous, nil
	}
	spec, err := k.Parse(current.Type, raw)
	if err != nil {
		return nil, err
	}
	focus, isFOCUS := spec.(destination.FOCUS)
	prior, _ := previous.(destination.FOCUS)
	if isFOCUS && focus.CostBasis != prior.CostBasis {
		return nil, problem.Invalid("settings.cost_basis", "cost_basis is immutable on a focus sink")
	}
	return spec, checkSpec(ctx, q, spec, previous, current.ProjectID)
}

func checkSpec(ctx context.Context, q database.Queryer, spec, previous destination.Spec, projectID *string) error {
	switch s := spec.(type) {
	case destination.StripeMeterSpec:
		return checkCustomers(ctx, q, s, projectID)
	case destination.FOCUS:
		return checkStart(ctx, q, s, previous)
	}
	return nil
}

func checkCustomers(ctx context.Context, q database.Queryer, spec destination.StripeMeterSpec, projectID *string) error {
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

func checkStart(ctx context.Context, q database.Queryer, spec destination.FOCUS, previous destination.Spec) error {
	start, err := spec.Start()
	if err != nil || start == nil {
		return err
	}
	if prior, ok := previous.(destination.FOCUS); ok && prior.StartDate != nil && *prior.StartDate == *spec.StartDate {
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

func checkCredential(spec destination.Spec, raw json.RawMessage, enabled, configured bool) error {
	if present(raw) {
		if err := destination.ValidateCredential(spec, raw); err != nil {
			return problem.Invalid("credential", err.Error())
		}
	}
	if _, ok := spec.(destination.StripeMeterSpec); ok && enabled && !configured {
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
	return &id, a.secrets.Keys.Store(ctx, tx, a.secrets.Installation, id, secrets.SinkCredential, raw, nil)
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

func checkStreams(k destination.Kind, streams []destination.Stream) error {
	if len(streams) < 1 || len(streams) > 6 {
		return problem.Invalid("streams", "streams must contain from 1 to 6 entries")
	}
	seen := map[destination.Stream]bool{}
	for _, stream := range streams {
		if !stream.Valid() || seen[stream] {
			return problem.Invalid("streams", "streams must contain distinct supported entries")
		}
		seen[stream] = true
	}
	switch {
	case k.Only == destination.MeteringStream && (len(streams) != 1 || streams[0] != destination.MeteringStream):
		return problem.Invalid("streams", fmt.Sprintf("%s sinks carry only the metering stream", k.Format))
	case k.Only == destination.FOCUSStream && (len(streams) != 1 || streams[0] != destination.FOCUSStream):
		return problem.Invalid("streams", "csv_gzip sinks carry only the focus stream")
	case k.Only != destination.FOCUSStream && seen[destination.FOCUSStream]:
		return problem.Invalid("streams", "the focus stream requires a csv_gzip object sink")
	}
	return nil
}
