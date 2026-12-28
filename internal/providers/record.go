package providers

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/probe"
	"github.com/tyk-swe/olp/internal/release"
)

type providerState string

const (
	stateDraft          providerState = "draft"
	stateActive         providerState = "active"
	maxSlots                          = 64
	grantEnrollmentOnly               = "A grant authenticates this provider: its credential versions come from grant enrollment, not a pasted credential."
)

type record struct {
	ID               string
	Name             string
	Kind             string
	State            providerState
	Connection       connection.Prepared
	ETag             string
	SlotsETag        string
	DraftDirty       bool
	ActiveRevision   *int
	ActiveRevisionID *string
	LastProbeAt      *time.Time
	LastProbeStatus  *string
	LastProbeDetail  *string
	CreatedBy        string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	ProjectID        *string
}

var recordColumns = "p.id::text,p.name,p.kind,p.state,p.configuration,p.etag::text,p.slots_etag::text,p.draft_dirty,p.active_revision,p.active_revision_id::text,p.last_probe_at,p.last_probe_status,p.last_probe_detail,p.created_by::text,p.created_at,p.updated_at,p.project_id::text," + release.PluginColumn("p")

var recordQuery = "SELECT " + recordColumns + " FROM olp.providers p WHERE p.id=$1"

func scanRecord(row pgx.Row) (*record, error) {
	var p record
	var configuration, plugin []byte
	err := row.Scan(&p.ID, &p.Name, &p.Kind, &p.State, &configuration, &p.ETag, &p.SlotsETag, &p.DraftDirty, &p.ActiveRevision, &p.ActiveRevisionID, &p.LastProbeAt, &p.LastProbeStatus, &p.LastProbeDetail, &p.CreatedBy, &p.CreatedAt, &p.UpdatedAt, &p.ProjectID, &plugin)
	if err != nil {
		return nil, err
	}
	p.Connection, err = connection.Load(configuration, plugin)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (p *record) target(credential []byte, probeModels ...string) probe.Target {
	return probe.Target{ProviderID: p.ID, Connection: p.Connection, Credential: credential, ProbeModels: probeModels}
}

func readProvider(ctx context.Context, q database.Queryer, id string) (*record, error) {
	return scanRecord(q.QueryRow(ctx, recordQuery, id))
}

func lockProvider(ctx context.Context, tx pgx.Tx, id string) (*record, error) {
	return scanRecord(tx.QueryRow(ctx, recordQuery+" FOR UPDATE", id))
}

// A provider outside p's scope is reported missing.
func visibleProvider(ctx context.Context, q database.Queryer, p authz.Principal, id string) (*record, error) {
	current, err := readProvider(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if err = p.Project(current.ProjectID, authz.View); err != nil {
		return nil, err
	}
	return current, nil
}

func (s *Server) visibleProvider(r *http.Request, p authz.Principal) (*record, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return nil, err
	}
	return visibleProvider(r.Context(), s.access.Pool, p, id)
}

func (s *Server) pagedVisibleProvider(r *http.Request, p authz.Principal) (*record, database.Pagination, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return nil, database.Pagination{}, err
	}
	page, err := httpkit.Page(r)
	if err != nil {
		return nil, database.Pagination{}, err
	}
	current, err := visibleProvider(r.Context(), s.access.Pool, p, id)
	if err != nil {
		return nil, database.Pagination{}, err
	}
	return current, page, nil
}

func touch(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	etag := ids.New()
	_, err := tx.Exec(ctx, "UPDATE olp.providers SET etag=$2,draft_dirty=true,updated_at=now() WHERE id=$1", id, etag)
	return etag, err
}

func touchSlots(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	etag := ids.New()
	_, err := tx.Exec(ctx, "UPDATE olp.providers SET etag=$2,slots_etag=$3,draft_dirty=true,updated_at=now() WHERE id=$1", id, etag, ids.New())
	return etag, err
}
