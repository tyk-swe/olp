package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/routing"
)

type revisionRow struct {
	ID                string
	ProviderID        string
	Revision          int
	Name              string
	Configuration     connection.Configuration
	Models            []routing.RevisionModel
	Slots             []routing.RevisionSlot
	CredentialVersion *int
	SourceETag        string
	ActivatedBy       string
	ActivatedAt       time.Time
}

const revisionColumns = "id::text,provider_id::text,revision,name,configuration,models,slots,credential_version,source_etag::text,activated_by::text,activated_at"

func scanRevision(row pgx.Row) (*revisionRow, error) {
	var v revisionRow
	var configuration, models, slots []byte
	if err := row.Scan(&v.ID, &v.ProviderID, &v.Revision, &v.Name, &configuration, &models, &slots, &v.CredentialVersion, &v.SourceETag, &v.ActivatedBy, &v.ActivatedAt); err != nil {
		return nil, err
	}
	document, err := connection.Decode(configuration)
	if err != nil {
		return nil, err
	}
	v.Configuration = document
	if err := json.Unmarshal(models, &v.Models); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(slots, &v.Slots); err != nil {
		return nil, err
	}
	v.ActivatedAt = v.ActivatedAt.UTC()
	return &v, nil
}

func loadRevision(ctx context.Context, q database.Queryer, providerID, ref string) (*revisionRow, error) {
	if n, err := strconv.Atoi(ref); err == nil {
		return scanRevision(q.QueryRow(ctx, "SELECT "+revisionColumns+" FROM olp.provider_revisions WHERE provider_id=$1 AND revision=$2", providerID, n))
	}
	id, err := ids.Parse(ref)
	if err != nil {
		return nil, problem.Fail(404, "not_found", "Unknown revision.")
	}
	return scanRevision(q.QueryRow(ctx, "SELECT "+revisionColumns+" FROM olp.provider_revisions WHERE provider_id=$1 AND id=$2", providerID, id))
}

func (v *revisionRow) counts() (models, capabilities, certified int64) {
	for _, m := range v.Models {
		models++
		for _, c := range m.Capabilities {
			capabilities++
			if c.Source == "certified" {
				certified++
			}
		}
	}
	return models, capabilities, certified
}

type revisionSummary struct {
	ID                          string    `json:"id"`
	ProviderID                  string    `json:"provider_id"`
	Revision                    int       `json:"revision"`
	Name                        string    `json:"name"`
	ConnectorReady              bool      `json:"connector_ready"`
	ActivatedBy                 string    `json:"activated_by"`
	ActivatedAt                 time.Time `json:"activated_at"`
	ModelCount                  int64     `json:"model_count"`
	EnabledModelCount           int64     `json:"enabled_model_count"`
	CapabilityCount             int64     `json:"capability_count"`
	CertifiedCapabilityCount    int64     `json:"certified_capability_count"`
	HistoricalCredentialVersion *int      `json:"historical_credential_version"`
}

type revisionListItem struct {
	revisionSummary
	Kind connectors.Kind `json:"kind"`
}

type revisionDetail struct {
	revisionSummary
	Configuration connection.Configuration `json:"configuration"`
	SourceETag    string                   `json:"source_etag"`
}

type revisionDiffReply struct {
	FromRevision                 int      `json:"from_revision"`
	ToRevision                   int      `json:"to_revision"`
	NetworkConfigurationChanged  bool     `json:"network_configuration_changed"`
	ProfileChanged               bool     `json:"profile_changed"`
	PluginChanged                bool     `json:"plugin_changed"`
	PluginOptionsChanged         bool     `json:"plugin_options_changed"`
	SemanticConfigurationChanged bool     `json:"semantic_configuration_changed"`
	ServingBindingChanged        bool     `json:"serving_binding_changed"`
	NameChanged                  bool     `json:"name_changed"`
	EndpointChanged              bool     `json:"endpoint_changed"`
	CloudContextChanged          bool     `json:"cloud_context_changed"`
	DeploymentChanged            bool     `json:"deployment_changed"`
	APIVersionChanged            bool     `json:"api_version_changed"`
	ConnectorChanged             bool     `json:"connector_changed"`
	CredentialChanged            bool     `json:"credential_changed"`
	ModelsAdded                  []string `json:"models_added"`
	ModelsRemoved                []string `json:"models_removed"`
	ModelsChanged                []string `json:"models_changed"`
	CapabilitiesAdded            []string `json:"capabilities_added"`
	CapabilitiesRemoved          []string `json:"capabilities_removed"`
}

func (v *revisionRow) summary() revisionSummary {
	models, capabilities, certified := v.counts()
	return revisionSummary{ID: v.ID, ProviderID: v.ProviderID, Revision: v.Revision, Name: v.Name, ConnectorReady: true, ActivatedBy: v.ActivatedBy, ActivatedAt: v.ActivatedAt, ModelCount: models, EnabledModelCount: models, CapabilityCount: capabilities, CertifiedCapabilityCount: certified, HistoricalCredentialVersion: v.CredentialVersion}
}

const revisionCountsLateral = " LEFT JOIN LATERAL (" +
	"SELECT count(*)::bigint AS model_count," +
	"COALESCE(sum(CASE WHEN jsonb_typeof(m->'capabilities')='array' THEN jsonb_array_length(m->'capabilities') ELSE 0 END),0)::bigint AS capability_count," +
	"COALESCE(sum((SELECT count(*) FROM jsonb_array_elements(CASE WHEN jsonb_typeof(m->'capabilities')='array' THEN m->'capabilities' ELSE '[]'::jsonb END) c WHERE c->>'source'='certified')),0)::bigint AS certified_capability_count" +
	" FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.models)='array' THEN r.models ELSE '[]'::jsonb END) m" +
	") mc ON true"

const revisionListQuery = "WITH page AS (" +
	"SELECT r.id,r.provider_id,r.revision,r.name," +
	"COALESCE(r.configuration->>'kind','') AS kind," +
	"r.credential_version,r.activated_by,r.activated_at,r.models" +
	" FROM olp.provider_revisions r" +
	" WHERE r.provider_id=$1 AND r.id<$2" +
	" ORDER BY r.id DESC LIMIT $3" +
	") SELECT r.id::text,r.provider_id::text,r.revision,r.name,r.kind," +
	"r.credential_version,r.activated_by::text,r.activated_at," +
	"COALESCE(mc.model_count,0)::bigint,COALESCE(mc.capability_count,0)::bigint,COALESCE(mc.certified_capability_count,0)::bigint" +
	" FROM page r" + revisionCountsLateral +
	" ORDER BY r.id DESC"

const revisionDetailSelect = "SELECT r.id::text,r.provider_id::text,r.revision,r.name,r.configuration," +
	"r.credential_version,r.source_etag::text,r.activated_by::text,r.activated_at," +
	"COALESCE(mc.model_count,0)::bigint,COALESCE(mc.capability_count,0)::bigint,COALESCE(mc.certified_capability_count,0)::bigint" +
	" FROM olp.provider_revisions r" + revisionCountsLateral

const (
	revisionDetailQueryByNumber = revisionDetailSelect + " WHERE r.provider_id=$1 AND r.revision=$2"
	revisionDetailQueryByID     = revisionDetailSelect + " WHERE r.provider_id=$1 AND r.id=$2"
)

const revisionModelsSelect = "SELECT COALESCE(mp.models,'[]'::jsonb)" +
	" FROM olp.provider_revisions r" +
	" LEFT JOIN LATERAL (" +
	"SELECT COALESCE(jsonb_agg(m.elem ORDER BY m.id COLLATE \"C\" DESC),'[]'::jsonb) AS models" +
	" FROM (" +
	"SELECT elem,COALESCE(elem->>'id','') AS id" +
	" FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.models)='array' THEN r.models ELSE '[]'::jsonb END) AS elem" +
	" WHERE COALESCE(elem->>'id','') COLLATE \"C\" < ($3::text) COLLATE \"C\"" +
	" ORDER BY COALESCE(elem->>'id','') COLLATE \"C\" DESC LIMIT $4" +
	") m" +
	") mp ON true"

const (
	revisionModelsQueryByNumber = revisionModelsSelect + " WHERE r.provider_id=$1 AND r.revision=$2"
	revisionModelsQueryByID     = revisionModelsSelect + " WHERE r.provider_id=$1 AND r.id=$2"
)

// RevisionListQuery returns the SQL query executed by GET /api/v1/providers/{provider_id}/revisions.
func RevisionListQuery() string {
	return revisionListQuery
}

// RevisionDetailQuery returns the SQL query executed by GET /api/v1/providers/{provider_id}/revisions/{revision_id} for UUID lookups.
func RevisionDetailQuery() string {
	return revisionDetailQueryByID
}

// RevisionModelsQuery returns the SQL query executed by GET /api/v1/providers/{provider_id}/revisions/{revision_id}/models for UUID lookups.
func RevisionModelsQuery() string {
	return revisionModelsQueryByID
}

func scanRevisionListItem(row pgx.Row) (revisionListItem, error) {
	var item revisionListItem
	var kind string
	if err := row.Scan(
		&item.ID, &item.ProviderID, &item.Revision, &item.Name, &kind,
		&item.HistoricalCredentialVersion, &item.ActivatedBy, &item.ActivatedAt,
		&item.ModelCount, &item.CapabilityCount, &item.CertifiedCapabilityCount,
	); err != nil {
		return revisionListItem{}, err
	}
	item.ConnectorReady = true
	item.EnabledModelCount = item.ModelCount
	item.ActivatedAt = item.ActivatedAt.UTC()
	item.Kind = connectors.Kind(kind)
	return item, nil
}

func scanRevisionDetail(row pgx.Row) (revisionDetail, error) {
	var detail revisionDetail
	var configuration []byte
	if err := row.Scan(
		&detail.ID, &detail.ProviderID, &detail.Revision, &detail.Name, &configuration,
		&detail.HistoricalCredentialVersion, &detail.SourceETag, &detail.ActivatedBy, &detail.ActivatedAt,
		&detail.ModelCount, &detail.CapabilityCount, &detail.CertifiedCapabilityCount,
	); err != nil {
		return revisionDetail{}, err
	}
	document, err := connection.Decode(configuration)
	if err != nil {
		return revisionDetail{}, err
	}
	detail.Configuration = document
	detail.ConnectorReady = true
	detail.EnabledModelCount = detail.ModelCount
	detail.ActivatedAt = detail.ActivatedAt.UTC()
	return detail, nil
}

func loadRevisionDetail(ctx context.Context, q database.Queryer, providerID, ref string) (revisionDetail, error) {
	if n, err := strconv.Atoi(ref); err == nil {
		return scanRevisionDetail(q.QueryRow(ctx, revisionDetailQueryByNumber, providerID, n))
	}
	id, err := ids.Parse(ref)
	if err != nil {
		return revisionDetail{}, problem.Fail(404, "not_found", "Unknown revision.")
	}
	return scanRevisionDetail(q.QueryRow(ctx, revisionDetailQueryByID, providerID, id))
}

func decodeRevisionModelsPage(raw []byte) ([]modelReply, error) {
	var models []routing.RevisionModel
	if err := json.Unmarshal(raw, &models); err != nil {
		return nil, err
	}
	items := make([]modelReply, 0, len(models))
	for _, m := range models {
		items = append(items, publishedModelReply(m))
	}
	return items, nil
}

func loadRevisionModelsPage(ctx context.Context, q database.Queryer, providerID, ref string, page database.Pagination) ([]modelReply, error) {
	var raw []byte
	if n, err := strconv.Atoi(ref); err == nil {
		if err := q.QueryRow(ctx, revisionModelsQueryByNumber, providerID, n, page.Before, page.Limit+1).Scan(&raw); err != nil {
			return nil, err
		}
		return decodeRevisionModelsPage(raw)
	}
	id, err := ids.Parse(ref)
	if err != nil {
		return nil, problem.Fail(404, "not_found", "Unknown revision.")
	}
	if err := q.QueryRow(ctx, revisionModelsQueryByID, providerID, id, page.Before, page.Limit+1).Scan(&raw); err != nil {
		return nil, err
	}
	return decodeRevisionModelsPage(raw)
}

func (s *Server) revisions(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	current, page, err := s.pagedVisibleProvider(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := s.access.Pool.Query(r.Context(), revisionListQuery, current.ID, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (revisionListItem, error) {
		return scanRevisionListItem(row)
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item revisionListItem) string { return item.ID }), nil
}

func (s *Server) revision(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	current, err := s.visibleProvider(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	detail, err := loadRevisionDetail(r.Context(), s.access.Pool, current.ID, r.PathValue("revision_id"))
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(detail), nil
}

func (s *Server) revisionModels(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	current, page, err := s.pagedVisibleProvider(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := loadRevisionModelsPage(r.Context(), s.access.Pool, current.ID, r.PathValue("revision_id"), page)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, modelID), nil
}

func capabilityKey(model string, c routing.RevisionCapability) string {
	return model + ":" + c.Operation + "/" + c.Surface + "/" + c.Mode
}

type revisionModelDiff struct {
	added       []string
	removed     []string
	changed     []string
	capsAdded   []string
	capsRemoved []string
}

func diffRevisionModels(from, to *revisionRow) (revisionModelDiff, error) {
	fromModels := make(map[string]routing.RevisionModel, len(from.Models))
	for _, m := range from.Models {
		fromModels[m.UpstreamModel] = m
	}
	toModels := make(map[string]routing.RevisionModel, len(to.Models))
	for _, m := range to.Models {
		toModels[m.UpstreamModel] = m
	}
	diff := revisionModelDiff{
		added:       []string{},
		removed:     []string{},
		changed:     []string{},
		capsAdded:   []string{},
		capsRemoved: []string{},
	}
	fromCaps, toCaps := map[string]bool{}, map[string]bool{}
	for name, m := range fromModels {
		for _, c := range m.Capabilities {
			fromCaps[capabilityKey(name, c)] = true
		}
		if _, ok := toModels[name]; !ok {
			diff.removed = append(diff.removed, name)
		}
	}
	for name, m := range toModels {
		for _, c := range m.Capabilities {
			toCaps[capabilityKey(name, c)] = true
		}
		before, ok := fromModels[name]
		if !ok {
			diff.added = append(diff.added, name)
			continue
		}
		same, err := sameJSON(before, m)
		if err != nil {
			return revisionModelDiff{}, err
		}
		factsMatch, err := sameModelFacts(from.Configuration.Options.Models[name], to.Configuration.Options.Models[name])
		if err != nil {
			return revisionModelDiff{}, err
		}
		if !same || !factsMatch {
			diff.changed = append(diff.changed, name)
		}
	}
	for key := range toCaps {
		if !fromCaps[key] {
			diff.capsAdded = append(diff.capsAdded, key)
		}
	}
	for key := range fromCaps {
		if !toCaps[key] {
			diff.capsRemoved = append(diff.capsRemoved, key)
		}
	}
	for _, list := range []*[]string{&diff.added, &diff.removed, &diff.changed, &diff.capsAdded, &diff.capsRemoved} {
		slices.Sort(*list)
	}
	return diff, nil
}

func sameModelFacts(before, after json.RawMessage) (bool, error) {
	if bytes.Equal(before, after) {
		return true, nil
	}
	left, err := connection.ModelFacts(before)
	if err != nil {
		return false, err
	}
	right, err := connection.ModelFacts(after)
	if err != nil {
		return false, err
	}
	return sameJSON(left, right)
}

func (v *revisionRow) slotVersions() map[string]int {
	return maps.Collect(func(yield func(string, int) bool) {
		for _, slot := range v.Slots {
			if slot.CredentialVersion != nil && !yield(slot.ID, *slot.CredentialVersion) {
				return
			}
		}
	})
}

func diffRevisions(from, to *revisionRow) (revisionDiffReply, error) {
	models, err := diffRevisionModels(from, to)
	if err != nil {
		return revisionDiffReply{}, err
	}
	a, b := from.Configuration, to.Configuration
	var cmpErr error
	changed := func(left, right any) bool {
		if cmpErr != nil {
			return false
		}
		same, err := sameJSON(left, right)
		if err != nil {
			cmpErr = err
		}
		return !same
	}
	networkChanged := changed(a.Options.Network, b.Options.Network)
	pluginOptionsChanged := changed(a.Options.PluginOptions, b.Options.PluginOptions)
	semanticHeadersChanged := changed(a.Options.SemanticHeaders, b.Options.SemanticHeaders)
	querySettingsChanged := changed(a.Options.QuerySettings, b.Options.QuerySettings)
	operationDefaultsChanged := changed(a.Options.OperationDefaults, b.Options.OperationDefaults)
	bindingsChanged := changed(a.Options.Bindings, b.Options.Bindings)
	batchStorageChanged := changed(a.BatchStorage, b.BatchStorage)
	if cmpErr != nil {
		return revisionDiffReply{}, cmpErr
	}
	return revisionDiffReply{
		FromRevision:                 from.Revision,
		ToRevision:                   to.Revision,
		NetworkConfigurationChanged:  networkChanged,
		ProfileChanged:               a.ProfileID != b.ProfileID || a.ProfileRevision != b.ProfileRevision,
		PluginChanged:                a.PluginDigest() != b.PluginDigest(),
		PluginOptionsChanged:         pluginOptionsChanged,
		SemanticConfigurationChanged: semanticHeadersChanged || querySettingsChanged || operationDefaultsChanged,
		ServingBindingChanged:        bindingsChanged || routing.ObservedPrincipal(from.Slots) != routing.ObservedPrincipal(to.Slots),
		NameChanged:                  from.Name != to.Name,
		EndpointChanged:              ptr.Value(a.Endpoint) != ptr.Value(b.Endpoint),
		CloudContextChanged:          ptr.Value(a.CloudRegion) != ptr.Value(b.CloudRegion) || ptr.Value(a.CloudProject) != ptr.Value(b.CloudProject) || batchStorageChanged,
		DeploymentChanged:            ptr.Value(a.Deployment) != ptr.Value(b.Deployment),
		APIVersionChanged:            ptr.Value(a.APIVersion) != ptr.Value(b.APIVersion),
		ConnectorChanged:             a.Kind != b.Kind || a.AuthMode != b.AuthMode || !slices.Equal(a.Options.CredentialHeaders, b.Options.CredentialHeaders),
		CredentialChanged:            ptr.Value(from.CredentialVersion) != ptr.Value(to.CredentialVersion) || !maps.Equal(from.slotVersions(), to.slotVersions()),
		ModelsAdded:                  models.added,
		ModelsRemoved:                models.removed,
		ModelsChanged:                models.changed,
		CapabilitiesAdded:            models.capsAdded,
		CapabilitiesRemoved:          models.capsRemoved,
	}, nil
}

func (s *Server) revisionDiff(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	current, err := s.visibleProvider(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	from, err := loadRevision(r.Context(), s.access.Pool, current.ID, r.URL.Query().Get("from"))
	if err != nil {
		return httpkit.Reply{}, err
	}
	to, err := loadRevision(r.Context(), s.access.Pool, current.ID, r.URL.Query().Get("to"))
	if err != nil {
		return httpkit.Reply{}, err
	}
	diff, err := diffRevisions(from, to)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(diff), nil
}

func sameJSON[T any](a, b T) (bool, error) {
	left, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	right, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(left, right), nil
}

type ProviderSnapshot struct {
	ID                    string
	Name                  string
	Project               *string
	Kind                  string
	Configuration         []byte
	Network               *string
	RevisionConfiguration []byte
	RevisionModels        []byte
	RevisionSlots         []byte
}

type ModelSnapshot struct {
	ProviderID    string
	UpstreamModel string
	DisplayName   string
	Enabled       bool
	Capabilities  []byte
}

type SlotSnapshot struct {
	ProviderID   string
	Name         string
	ID           string
	Default      bool
	Position     int
	Enabled      bool
	Priority     int
	Weight       int64
	CredentialID *string
	Restrictions []byte
	Limits       []byte
	Usable       *string
	PluginDigest string
	ProfileID    string
}

func ReadProviderSnapshots(ctx context.Context, q database.Queryer) ([]ProviderSnapshot, error) {
	rows, err := q.Query(ctx, `SELECT p.id::text,p.name,pr.name,p.kind,p.configuration,
	(SELECT c.id::text FROM olp.provider_network_credentials c WHERE c.id::text=p.configuration#>>'{options,network,credential_id}' AND c.provider_id=p.id AND c.revoked_at IS NULL),
	r.configuration,r.models,r.slots
	FROM olp.providers p LEFT JOIN olp.projects pr ON pr.id=p.project_id
	LEFT JOIN olp.provider_revisions r ON r.id=p.active_revision_id AND p.state IN ('active','disabled')`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ProviderSnapshot])
}

func ReadModelSnapshots(ctx context.Context, q database.Queryer) ([]ModelSnapshot, error) {
	rows, err := q.Query(ctx, `SELECT provider_id::text,upstream_model,display_name,enabled,capabilities FROM olp.provider_models ORDER BY provider_id,upstream_model`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ModelSnapshot])
}

func ReadSlotSnapshots(ctx context.Context, q database.Queryer) ([]SlotSnapshot, error) {
	rows, err := q.Query(ctx, `SELECT s.provider_id::text,s.name,s.id::text,s.is_default,s.position,s.enabled,s.priority,s.weight,s.credential_id::text,s.restrictions,s.limits,
	c.id::text,coalesce(c.plugin_digest,''),coalesce(c.profile_id,'')
	FROM olp.provider_slots s LEFT JOIN olp.provider_credentials c ON c.id=s.credential_id AND c.revoked_at IS NULL
	AND NOT EXISTS (SELECT 1 FROM olp.provider_grants g WHERE g.credential_id=c.id AND g.lapsed_at IS NOT NULL)
	ORDER BY s.provider_id,s.position`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[SlotSnapshot])
}

type ProjectProvider struct {
	ID            string
	Configuration connection.Configuration
}

type RevisionLabels struct {
	Provider string
	Project  string
	Models   []routing.RevisionModel
}

func ReadProjectProvider(ctx context.Context, q database.Queryer, name, projectID string) (ProjectProvider, bool, error) {
	var provider ProjectProvider
	err := q.QueryRow(ctx, `SELECT id::text,configuration FROM olp.providers WHERE lower(name)=lower($1) AND project_id=$2`, name, projectID).Scan(&provider.ID, &provider.Configuration)
	if errors.Is(err, pgx.ErrNoRows) {
		return ProjectProvider{}, false, nil
	}
	return provider, err == nil, err
}

func ReadActiveRevision(ctx context.Context, q database.Queryer, name, projectID string) (routing.ProviderRevision, bool, error) {
	var current routing.ProviderRevision
	err := q.QueryRow(ctx, `SELECT p.id::text,v.id::text,p.name,p.state,p.project_id::text,v.configuration,v.models,v.slots FROM olp.providers p JOIN olp.provider_revisions v ON v.id=p.active_revision_id WHERE lower(p.name)=lower($1) AND p.project_id=$2 AND p.state='active'`, name, projectID).Scan(&current.ID, &current.RevisionID, &current.Name, &current.State, &current.ProjectID, &current.Configuration, &current.Models, &current.Slots)
	if errors.Is(err, pgx.ErrNoRows) {
		return routing.ProviderRevision{}, false, nil
	}
	return current, err == nil, err
}

func ReadRevisionLabels(ctx context.Context, q database.Queryer, revisionID, providerID string) (RevisionLabels, error) {
	var revision RevisionLabels
	err := q.QueryRow(ctx, `SELECT p.name,j.name,v.models FROM olp.provider_revisions v JOIN olp.providers p ON p.id=v.provider_id JOIN olp.projects j ON j.id=p.project_id WHERE v.id=$1 AND p.id=$2`, revisionID, providerID).Scan(&revision.Provider, &revision.Project, &revision.Models)
	return revision, err
}
