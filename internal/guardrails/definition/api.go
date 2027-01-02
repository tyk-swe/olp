package definition

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/guardrails/activation"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type API struct {
	server  *access.Server
	publish activation.Publisher
}

func NewAPI(server *access.Server, publish activation.Publisher) *API {
	return &API{server: server, publish: publish}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/guardrails", a.list)
	a.server.Route(mux, "POST /api/v1/guardrails", a.create, access.MaxBody(128<<10))
	a.server.Route(mux, "GET /api/v1/guardrails/{guardrail_id}", a.get)
	a.server.Route(mux, "GET /api/v1/guardrails/{guardrail_id}/revisions/{revision_id}", a.revision)
	a.server.Route(mux, "PUT /api/v1/guardrails/{guardrail_id}", a.update, access.MaxBody(128<<10))
	a.server.Route(mux, "DELETE /api/v1/guardrails/{guardrail_id}", a.retire)
	a.server.Route(mux, "POST /api/v1/guardrails/{guardrail_id}/activate", activation.Handler(a.server, a.publish, lineage{}, "guardrail_id", "guardrails"))
}

type revision struct {
	ID            string          `json:"id"`
	GuardrailID   string          `json:"guardrail_id"`
	Revision      int64           `json:"revision"`
	CreatedAt     time.Time       `json:"created_at"`
	Configuration json.RawMessage `json:"configuration"`
	TimeoutMS     int64           `json:"timeout_ms"`
	OnError       string          `json:"on_error"`
}

func (a *API) list(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	if len(search) > 200 {
		return httpkit.Reply{}, problem.Invalid("search", "Use at most 200 bytes.")
	}
	if search != "" {
		search = httpkit.EscapeLikePattern(search)
	}
	rows, err := a.server.Pool.Query(r.Context(), selected+" WHERE g.retired_at IS NULL AND g.id<$1 AND ($2 OR g.project_id=ANY($3::uuid[])) AND ($5='' OR g.name ILIKE $5) ORDER BY g.id DESC LIMIT $4", page.Before, p.AllProjects, p.ProjectIDs(), page.Limit+1, search)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Definition, error) { return scan(row) })
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item Definition) string { return item.ID }), nil
}

func (a *API) get(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "guardrail_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	value, err := load(r.Context(), a.server.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Project(&value.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(value, value.ETag), nil
}

func (a *API) revision(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "guardrail_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	revisionID, err := httpkit.IDParam(r, "revision_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	current, err := load(r.Context(), a.server.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Project(&current.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	value := revision{ID: revisionID, GuardrailID: id}
	if err = a.server.Pool.QueryRow(r.Context(), "SELECT revision,created_at,configuration,timeout_ms,on_error FROM olp.guardrail_revisions WHERE guardrail_id=$1 AND id=$2", id, revisionID).Scan(&value.Revision, &value.CreatedAt, &value.Configuration, &value.TimeoutMS, &value.OnError); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(value, revisionID), nil
}

func (a *API) create(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	in, change, err := decode(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	return access.Mutate(a.server, r, access.Named("guardrails", in.ProjectID, in.Name), in, func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		if in.Type == "" {
			return struct{}{}, problem.Invalid("type", "Choose a guardrail type.")
		}
		if in.ProjectID == nil {
			return struct{}{}, problem.Invalid("project_id", "Choose the owning project.")
		}
		return struct{}{}, a.server.RequireProject(ctx, tx, p, in.ProjectID)
	}, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		value, err := a.save(r, tx, p, nil, change, *in.ProjectID, in.Type, in.Configuration)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply := httpkit.Detail(value, value.ETag)
		reply.Status, reply.Location = http.StatusCreated, "/api/v1/guardrails/"+value.ID
		return reply, access.Event{Action: "guardrail.create", Resource: "guardrail", ID: value.ID, After: value}, nil
	})
}

func (a *API) update(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "guardrail_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	in, change, err := decode(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, access.ProjectRow("guardrails", id), in, a.locked(r, id), func(tx pgx.Tx, p authz.Principal, current Definition) (httpkit.Reply, access.Event, error) {
		if err := changeable(r, current); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if in.ProjectID != nil && *in.ProjectID != current.ProjectID || in.Type != "" && in.Type != current.Type {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("project_id", "A guardrail's project and type are immutable.")
		}
		value, err := a.save(r, tx, p, &current, change, current.ProjectID, current.Type, in.Configuration)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(value, value.ETag), access.Event{Action: "guardrail.update", Resource: "guardrail", ID: value.ID, Before: current, After: value}, nil
	})
}

func (a *API) retire(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "guardrail_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	return access.Mutate(a.server, r, access.ProjectRow("guardrails", id), input{}, a.locked(r, id), func(tx pgx.Tx, p authz.Principal, current Definition) (httpkit.Reply, access.Event, error) {
		if err := changeable(r, current); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := retire(ctx, tx, id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{
			Action:   "guardrail.retire",
			Resource: "guardrail",
			ID:       id,
			Before:   current,
			After:    map[string]any{"id": id, "retired": true},
		}, nil
	})
}

func decode(r *http.Request) (input, edit, error) {
	var in input
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return input{}, edit{}, err
	}
	change, err := parseEdit(in)
	return in, change, err
}

func (a *API) locked(r *http.Request, id string) func(pgx.Tx, authz.Principal) (Definition, error) {
	return func(tx pgx.Tx, p authz.Principal) (Definition, error) {
		current, err := lock(r.Context(), tx, id)
		if err != nil {
			return Definition{}, err
		}
		return current, p.Project(&current.ProjectID, authz.Change)
	}
}

func changeable(r *http.Request, current Definition) error {
	if err := httpkit.Match(r, current.ETag); err != nil {
		return err
	}
	if current.RetiredAt != nil {
		return problem.Fail(http.StatusConflict, "guardrail_retired", "Create a new guardrail rather than changing retained history.")
	}
	return nil
}

func (a *API) save(r *http.Request, tx pgx.Tx, p authz.Principal, current *Definition, change edit, project string, kind guardrails.Kind, configuration json.RawMessage) (Definition, error) {
	ctx := r.Context()
	draft, err := change.draft(project, kind, current)
	if err != nil {
		return Definition{}, err
	}
	saved, err := Save(ctx, tx, p.UserID(), current, draft)
	if database.IsUniqueViolation(err) {
		return Definition{}, problem.Fail(http.StatusConflict, "guardrail_exists", "Choose an unused guardrail name in this project.")
	}
	if err != nil {
		return Definition{}, err
	}
	value, err := load(ctx, tx, saved.ID)
	if err != nil {
		return Definition{}, err
	}
	if acknowledgesEgress(configuration) {
		if err = access.Audit(ctx, tx, r, p.Actor(), "guardrail.content_egress_acknowledged", "guardrail", saved.ID, "success"); err != nil {
			return Definition{}, err
		}
	}
	return value, nil
}
