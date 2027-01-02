package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const maxSinks = 1000

type API struct {
	server  *access.Server
	egress  *egress.Policy
	secrets secrets.SecretStore
	sender  *destination.Sender
	limiter *destination.TestLimiter
}

func NewAPI(server *access.Server, policy *egress.Policy, store secrets.SecretStore) *API {
	var sender *destination.Sender
	if policy != nil {
		sender = destination.NewSender(policy, os.Getenv, store.Installation)
	}
	return NewAPIWithSender(server, policy, store, sender)
}

func NewAPIWithSender(server *access.Server, policy *egress.Policy, store secrets.SecretStore, sender *destination.Sender) *API {
	return &API{
		server:  server,
		egress:  policy,
		secrets: store,
		sender:  sender,
		limiter: destination.NewTestLimiter(destination.TestRateLimit, destination.TestRateWindow, maxSinks),
	}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/observability/sinks", a.list)
	a.server.Route(mux, "POST /api/v1/observability/sinks", a.create)
	a.server.Route(mux, "GET /api/v1/observability/sinks/{export_sink_id}", a.detail)
	a.server.Route(mux, "PATCH /api/v1/observability/sinks/{export_sink_id}", a.update)
	a.server.Route(mux, "DELETE /api/v1/observability/sinks/{export_sink_id}", a.delete)
	a.server.Route(mux, "POST /api/v1/observability/sinks/{export_sink_id}/test", a.test, access.Deadline(destination.DeliveryTimeout+5*time.Second))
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
	ProjectID   *string              `json:"project_id"`
	Name        string               `json:"name"`
	Type        destination.Type     `json:"type"`
	Destination string               `json:"destination"`
	Streams     []destination.Stream `json:"streams"`
	Format      destination.Format   `json:"format"`
	Filter      json.RawMessage      `json:"filter"`
	Settings    json.RawMessage      `json:"settings"`
	Credential  json.RawMessage      `json:"credential"`
	Enabled     *bool                `json:"enabled"`
}

type sinkValues struct {
	name     string
	filter   destination.Filter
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
	return access.Mutate(a.server, r, access.Create("export_sinks", projectID, strings.TrimSpace(input.Name)).And(access.Change("export_sink_limit", "")), input, func(tx pgx.Tx, p authz.Principal) (sinkValues, error) {
		if err := RequireScope(ctx, a.server, tx, p, projectID); err != nil {
			return sinkValues{}, err
		}
		filter, err := a.filter(ctx, tx, input.Filter, projectID)
		if err != nil {
			return sinkValues{}, err
		}
		k, err := destination.Lookup(input.Type, input.Format)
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
		spec, err := k.Parse(input.Type, input.Settings)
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
	Name            *string         `json:"name"`
	Destination     *string         `json:"destination"`
	Filter          json.RawMessage `json:"filter"`
	Settings        json.RawMessage `json:"settings"`
	Credential      json.RawMessage `json:"credential"`
	CredentialPatch json.RawMessage `json:"credential_patch"`
	Enabled         *bool           `json:"enabled"`
}

func (a *API) lockForWrite(r *http.Request, tx pgx.Tx, p authz.Principal, id string) (stored, error) {
	current, err := lockSink(r.Context(), tx, id)
	if err != nil {
		return stored{}, err
	}
	if err := RequireScope(r.Context(), a.server, tx, p, current.ProjectID); err != nil {
		return stored{}, err
	}
	return current, httpkit.Match(r, current.ETag)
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
	return access.Transact(a.server, r, access.ProjectRow("export_sinks", id), func(tx pgx.Tx, p authz.Principal) (stored, error) {
		return a.lockForWrite(r, tx, p, id)
	}, func(tx pgx.Tx, _ authz.Principal, current stored) (httpkit.Reply, access.Event, error) {
		k, err := destination.Lookup(current.Type, current.Format)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		previous, err := k.Parse(current.Type, current.Settings)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		filter, err := a.updatedFilter(ctx, tx, input.Filter, current)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		name := strings.TrimSpace(ptr.Or(input.Name, current.Name))
		target := ptr.Or(input.Destination, current.Destination)
		enabled := ptr.Or(input.Enabled, current.Enabled)
		spec, err := a.updatedSpec(ctx, tx, k, input.Settings, previous, current)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := checkName(name); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := a.checkTarget(k, target, filter); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if target != current.Destination && current.CredentialID != nil && input.Credential == nil {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("credential", "changing the destination requires a replacement credential or null")
		}
		if present(input.CredentialPatch) {
			if input.Credential != nil {
				return httpkit.Reply{}, access.Event{}, problem.Invalid("credential_patch", "send credential or credential_patch, not both")
			}
			kept, err := destination.ReadCredential(ctx, tx, a.secrets.Keys, a.secrets.Installation, current.CredentialID)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			defer clear(kept)
			if input.Credential, err = destination.MergeCredential(spec, kept, input.CredentialPatch); err != nil {
				return httpkit.Reply{}, access.Event{}, problem.Invalid("credential_patch", err.Error())
			}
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
		if _, err := tx.Exec(ctx, updateSinkSQL, current.ID, name, target, filter, enabled, etag, settings); err != nil {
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
	return access.Transact(a.server, r, access.ProjectRow("export_sinks", id), func(tx pgx.Tx, p authz.Principal) (stored, error) {
		return a.lockForWrite(r, tx, p, id)
	}, func(tx pgx.Tx, _ authz.Principal, current stored) (httpkit.Reply, access.Event, error) {
		if _, err := tx.Exec(ctx, deleteSinkSQL, current.ID); err != nil {
			if database.IsForeignKeyViolation(err) {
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
	return httpkit.ListReplyBy(gaps, page, func(g gap) string { return g.ID }), nil
}
