package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/network"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/release"
)

type providerSummary struct {
	ID                       string        `json:"id"`
	Name                     string        `json:"name"`
	Kind                     string        `json:"kind"`
	VendorID                 *string       `json:"vendor_id"`
	ProjectID                *string       `json:"project_id"`
	ProjectName              *string       `json:"project_name"`
	State                    providerState `json:"state"`
	ConnectorReady           bool          `json:"connector_ready"`
	ETag                     string        `json:"etag"`
	PendingActivation        bool          `json:"pending_activation"`
	ActiveRevision           *int          `json:"active_revision"`
	CreatedByEmail           *string       `json:"created_by_email"`
	LastProbeAt              *time.Time    `json:"last_probe_at"`
	LastProbeStatus          *string       `json:"last_probe_status"`
	CreatedAt                time.Time     `json:"created_at"`
	UpdatedAt                time.Time     `json:"updated_at"`
	ModelCount               int64         `json:"model_count"`
	EnabledModelCount        int64         `json:"enabled_model_count"`
	CapabilityCount          int64         `json:"capability_count"`
	CertifiedCapabilityCount int64         `json:"certified_capability_count"`
}

type detail struct {
	providerSummary
	Configuration            connection.Configuration `json:"configuration"`
	DraftCredentialID        *string                  `json:"draft_credential_id"`
	DraftCredentialVersion   *int                     `json:"draft_credential_version"`
	RuntimeCredentialID      *string                  `json:"runtime_credential_id"`
	RuntimeCredentialVersion *int                     `json:"runtime_credential_version"`
	LastProbeDetail          *string                  `json:"last_probe_detail"`
}

var detailQuery = "SELECT " + recordColumns + ",pr.name,u.email," +
	"COALESCE(pm.model_count,0),COALESCE(pm.enabled_model_count,0),COALESCE(pm.capability_count,0),COALESCE(pm.certified_capability_count,0)," +
	"d.credential_id::text,dc.version,EXISTS(SELECT 1 FROM olp.provider_slots available JOIN olp.provider_credentials secret ON secret.id=available.credential_id WHERE available.provider_id=p.id AND available.enabled AND secret.revoked_at IS NULL),rc.id::text,rc.version" +
	" FROM olp.providers p JOIN olp.users u ON u.id=p.created_by LEFT JOIN olp.projects pr ON pr.id=p.project_id" +
	" LEFT JOIN LATERAL (SELECT count(*) AS model_count,count(*) FILTER (WHERE m.enabled) AS enabled_model_count," +
	"COALESCE(sum(jsonb_array_length(m.capabilities)),0)::bigint AS capability_count," +
	"COALESCE(sum((SELECT count(*) FROM jsonb_array_elements(m.capabilities) c WHERE c->>'source'='certified')),0)::bigint AS certified_capability_count" +
	" FROM olp.provider_models m WHERE m.provider_id=p.id) pm ON true" +
	" LEFT JOIN olp.provider_slots d ON d.provider_id=p.id AND d.is_default" +
	" LEFT JOIN olp.provider_credentials dc ON dc.id=d.credential_id" +
	" LEFT JOIN olp.provider_revisions r ON r.id=p.active_revision_id" +
	" LEFT JOIN olp.provider_credentials rc ON rc.provider_id=p.id AND rc.version=r.credential_version"

func (s *Drafts) scanDetail(row pgx.Row) (*detail, error) {
	var p record
	var configuration, plugin []byte
	var d detail
	var usableCredential bool
	err := row.Scan(&p.ID, &p.Name, &p.Kind, &p.State, &configuration, &p.ETag, &p.SlotsETag, &p.DraftDirty, &p.ActiveRevision, &p.ActiveRevisionID, &p.LastProbeAt, &p.LastProbeStatus, &p.LastProbeDetail, &p.CreatedBy, &p.CreatedAt, &p.UpdatedAt, &p.ProjectID, &plugin,
		&d.ProjectName, &d.CreatedByEmail, &d.ModelCount, &d.EnabledModelCount, &d.CapabilityCount, &d.CertifiedCapabilityCount,
		&d.DraftCredentialID, &d.DraftCredentialVersion, &usableCredential, &d.RuntimeCredentialID, &d.RuntimeCredentialVersion)
	if err != nil {
		return nil, err
	}
	p.Connection, err = connection.Load(configuration, plugin)
	if err != nil {
		return nil, err
	}
	document := p.Connection.Document()
	d.ID, d.Name, d.Kind, d.State, d.ETag = p.ID, p.Name, p.Kind, p.State, p.ETag
	d.ProjectID = p.ProjectID
	d.VendorID = document.Options.VendorID
	d.Configuration = document
	d.PendingActivation = p.DraftDirty
	d.ActiveRevision = p.ActiveRevision
	d.LastProbeAt, d.LastProbeStatus, d.LastProbeDetail = p.LastProbeAt, p.LastProbeStatus, p.LastProbeDetail
	d.CreatedAt, d.UpdatedAt = p.CreatedAt.UTC(), p.UpdatedAt.UTC()
	d.ConnectorReady = p.Connection.Transport().Validate(s.egress) == nil && (!document.CredentialRequired() || usableCredential)
	return &d, nil
}

func (s *Drafts) detail(ctx context.Context, q database.Queryer, id string) (*detail, error) {
	return s.scanDetail(q.QueryRow(ctx, detailQuery+" WHERE p.id=$1", id))
}

func (s *Drafts) visibleDetail(ctx context.Context, q database.Queryer, p authz.Principal, id string) (*detail, error) {
	d, err := s.detail(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if err := p.Project(d.ProjectID, authz.View); err != nil {
		return nil, err
	}
	return d, nil
}

func (s *Drafts) detailReply(ctx context.Context, q database.Queryer, id string) (httpkit.Reply, error) {
	d, err := s.detail(ctx, q, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(d, d.ETag), nil
}

const listSummaryQuery = "WITH page AS (" +
	"SELECT p.id,p.name,p.kind,p.state,p.etag,p.draft_dirty,p.active_revision," +
	"p.last_probe_at,p.last_probe_status,p.created_by,p.created_at,p.updated_at,p.project_id," +
	"p.configuration->'options'->>'vendor_id' AS vendor_id," +
	"COALESCE(p.configuration->>'auth_mode','') AS auth_mode," +
	"COALESCE(p.configuration->>'endpoint','') AS endpoint," +
	"COALESCE(p.configuration->>'profile_id','') AS profile_id," +
	"COALESCE(p.configuration->>'cloud_region','') AS cloud_region," +
	"COALESCE(p.configuration->>'cloud_project','') AS cloud_project," +
	"p.configuration->'options'->'network' AS network" +
	" FROM olp.providers p" +
	" WHERE p.id<$1 AND ($2='' OR p.name ILIKE '%'||$2||'%') AND ($3 OR p.project_id=ANY($4::uuid[]))" +
	" ORDER BY p.id DESC LIMIT $5" +
	") SELECT p.id::text,p.name,p.kind,p.state,p.etag::text,p.draft_dirty,p.active_revision," +
	"p.last_probe_at,p.last_probe_status,p.created_at,p.updated_at,p.project_id::text," +
	"pr.name,u.email," +
	"COALESCE(pm.model_count,0),COALESCE(pm.enabled_model_count,0),COALESCE(pm.capability_count,0),COALESCE(pm.certified_capability_count,0)," +
	"EXISTS(SELECT 1 FROM olp.provider_slots available JOIN olp.provider_credentials secret ON secret.id=available.credential_id WHERE available.provider_id=p.id AND available.enabled AND secret.revoked_at IS NULL)," +
	"p.vendor_id,p.auth_mode,p.endpoint,p.profile_id,p.cloud_region,p.cloud_project,p.network" +
	" FROM page p JOIN olp.users u ON u.id=p.created_by LEFT JOIN olp.projects pr ON pr.id=p.project_id" +
	" LEFT JOIN LATERAL (SELECT count(*) AS model_count,count(*) FILTER (WHERE m.enabled) AS enabled_model_count," +
	"COALESCE(sum(jsonb_array_length(m.capabilities)),0)::bigint AS capability_count," +
	"COALESCE(sum((SELECT count(*) FROM jsonb_array_elements(m.capabilities) c WHERE c->>'source'='certified')),0)::bigint AS certified_capability_count" +
	" FROM olp.provider_models m WHERE m.provider_id=p.id) pm ON true" +
	" ORDER BY p.id DESC"

// ListSummaryQuery returns the SQL query executed by GET /api/v1/providers.
func ListSummaryQuery() string {
	return listSummaryQuery
}

func (s *Drafts) scanSummary(row pgx.Row) (providerSummary, error) {
	var summary providerSummary
	var usableCredential bool
	var vendorID *string
	var authMode, endpoint, profileID, cloudRegion, cloudProject string
	var networkRaw []byte
	err := row.Scan(
		&summary.ID, &summary.Name, &summary.Kind, &summary.State, &summary.ETag, &summary.PendingActivation, &summary.ActiveRevision,
		&summary.LastProbeAt, &summary.LastProbeStatus, &summary.CreatedAt, &summary.UpdatedAt, &summary.ProjectID,
		&summary.ProjectName, &summary.CreatedByEmail,
		&summary.ModelCount, &summary.EnabledModelCount, &summary.CapabilityCount, &summary.CertifiedCapabilityCount,
		&usableCredential, &vendorID, &authMode, &endpoint, &profileID, &cloudRegion, &cloudProject, &networkRaw,
	)
	if err != nil {
		return providerSummary{}, err
	}
	kind := connectors.Kind(summary.Kind)
	summary.VendorID = connection.DefaultVendor(kind, vendorID)
	summary.CreatedAt, summary.UpdatedAt = summary.CreatedAt.UTC(), summary.UpdatedAt.UTC()
	ready, err := s.summaryConnectorReady(kind, connectors.AuthMode(authMode), endpoint, profileID, cloudRegion, cloudProject, networkRaw, usableCredential)
	if err != nil {
		return providerSummary{}, err
	}
	summary.ConnectorReady = ready
	return summary, nil
}

func (s *Drafts) summaryConnectorReady(kind connectors.Kind, authMode connectors.AuthMode, endpoint, profileID, cloudRegion, cloudProject string, networkRaw []byte, usableCredential bool) (bool, error) {
	var netOpts *network.Options
	if trimmed := bytes.TrimSpace(networkRaw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var decoded network.Options
		if err := json.Unmarshal(trimmed, &decoded); err != nil {
			return false, err
		}
		netOpts = &decoded
	}
	if connectors.SecretRequired(authMode) && !usableCredential {
		return false, nil
	}
	if err := s.egress.ValidateConnection(netOpts); err != nil {
		return false, nil
	}
	if endpoint == "" {
		resolvedProfile, _ := connectors.ProfileDefaults(kind, profileID, "")
		endpoint = transport.Endpoints().DefaultProfileEndpoint(kind, resolvedProfile, cloudRegion, cloudProject)
	}
	u, err := s.egress.ValidateEndpoint(endpoint)
	if err != nil {
		return false, nil
	}
	if kind == connectors.KindVertexAI {
		cfg := connectors.Config{Kind: kind, ProfileID: profileID, Endpoint: endpoint, CloudRegion: cloudRegion, CloudProject: cloudProject}
		if !cfg.VertexDestination(u) {
			return false, nil
		}
	}
	return true, nil
}

func (s *Server) providers(r *http.Request, principal authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	if len(search) > 100 {
		return httpkit.Reply{}, problem.Invalid("search", "Use at most 100 characters.")
	}
	rows, err := s.access.Pool.Query(r.Context(), listSummaryQuery, page.Before, search, principal.AllProjects, principal.ProjectIDs(), page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	var items []providerSummary
	for rows.Next() {
		summary, err := s.drafts.scanSummary(rows)
		if err != nil {
			return httpkit.Reply{}, err
		}
		items = append(items, summary)
	}
	if err = rows.Err(); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item providerSummary) string { return item.ID }), nil
}

func (s *Server) provider(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	d, err := s.drafts.visibleDetail(r.Context(), s.access.Pool, p, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(d, d.ETag), nil
}

func ReadProviderNames(ctx context.Context, q database.Queryer) (map[string]string, error) {
	rows, err := q.Query(ctx, "SELECT id::text,name FROM olp.providers")
	if err != nil {
		return nil, err
	}
	type named struct{ ID, Name string }
	entries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[named])
	if err != nil {
		return nil, err
	}
	return maps.Collect(func(yield func(string, string) bool) {
		for _, entry := range entries {
			if !yield(entry.ID, entry.Name) {
				return
			}
		}
	}), nil
}

// Deletion is deliberately separate from disable: it removes an unused draft,
// while published revisions and retained evidence remain addressable.
func (s *Server) deleteProvider(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Remove(s.access, r, access.ProjectRow("providers", id).Authority(), map[string]string{"provider_id": id}, changeable(r.Context(), id), func(tx pgx.Tx, p authz.Principal, current *record) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var used bool
		if err := tx.QueryRow(r.Context(), `SELECT
 EXISTS(SELECT 1 FROM olp.route_drafts d,jsonb_array_elements(d.targets) t
 WHERE t->>'provider_id'=$1 AND NOT (
  d.state='validated' AND EXISTS(
   SELECT 1 FROM olp.route_revisions v
   WHERE v.id=d.based_on_revision_id AND v.source_draft_id=d.id AND v.targets=d.targets
  )
 ))
 OR EXISTS(SELECT 1 FROM olp.routes r JOIN olp.route_revisions v ON v.id=r.latest_revision_id,
 jsonb_array_elements(v.targets) t WHERE r.state='active' AND t->>'provider_id'=$1)`, id).Scan(&used); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if current.State == stateActive || used {
			return httpkit.Reply{}, access.Event{}, problem.Fail(409, "provider_in_use", "Disable the provider and remove it from active routes and route drafts before deleting it.")
		}
		if err := grants.DiscardProvider(r.Context(), tx, id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		rows, err := tx.Query(r.Context(), `SELECT id::text FROM olp.provider_credentials WHERE provider_id=$1
 UNION SELECT id::text FROM olp.provider_network_credentials WHERE provider_id=$1`, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		secretIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = tx.Exec(r.Context(), "DELETE FROM olp.providers WHERE id=$1", id); err != nil {
			if database.IsForeignKeyViolation(err) {
				return httpkit.Reply{}, access.Event{}, problem.Fail(409, "provider_in_use", "The provider has dependent resources or retained history.")
			}
			return httpkit.Reply{}, access.Event{}, err
		}
		if err = secrets.Delete(r.Context(), tx, secrets.ProviderCredential, secretIDs...); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{
			Action:   "provider.delete",
			Resource: "provider",
			ID:       id,
			Project:  current.ProjectID,
			Before: map[string]any{
				"id":         id,
				"name":       current.Name,
				"state":      current.State,
				"project_id": current.ProjectID,
			},
		}, nil
	})
}
