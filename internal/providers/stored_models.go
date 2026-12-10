package providers

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/routing"
)

type storedCapability struct {
	connection.Capability
	Source                string     `json:"source"`
	CertifiedAt           *time.Time `json:"certified_at"`
	CredentialFingerprint string     `json:"credential_fingerprint,omitempty"`
	ToolCalls             bool       `json:"tool_calls,omitempty"`
}

type storedModel struct {
	ID            string             `json:"id"`
	UpstreamModel string             `json:"upstream_model"`
	DisplayName   string             `json:"display_name"`
	Enabled       bool               `json:"enabled"`
	Capabilities  []storedCapability `json:"capabilities"`
	DiscoveredAt  *time.Time         `json:"discovered_at"`
	Listing       *routing.RevisionListing
}

const modelColumns = "id::text,upstream_model,display_name,enabled,capabilities,discovered_at,discovered_listing_endpoint,discovered_listing_api_version,discovered_listing_credential_id::text,discovered_listing_credential_version,discovered_listing_at"

func scanModel(row pgx.Row) (storedModel, error) {
	var m storedModel
	var capabilities []byte
	var listingEndpoint, listingAPIVersion, listingCredentialID *string
	var listingCredentialVersion *int
	var listingAt *time.Time
	if err := row.Scan(&m.ID, &m.UpstreamModel, &m.DisplayName, &m.Enabled, &capabilities, &m.DiscoveredAt, &listingEndpoint, &listingAPIVersion, &listingCredentialID, &listingCredentialVersion, &listingAt); err != nil {
		return storedModel{}, err
	}
	if listingEndpoint != nil && listingAPIVersion != nil && listingCredentialID != nil && listingCredentialVersion != nil && listingAt != nil {
		m.Listing = &routing.RevisionListing{Endpoint: *listingEndpoint, APIVersion: *listingAPIVersion, CredentialID: *listingCredentialID, CredentialVersion: *listingCredentialVersion, ListedAt: listingAt.UTC()}
	}
	if err := json.Unmarshal(capabilities, &m.Capabilities); err != nil {
		return storedModel{}, err
	}
	if m.Capabilities == nil {
		m.Capabilities = []storedCapability{}
	}
	return m, nil
}

func loadModels(ctx context.Context, q database.Queryer, providerID string) ([]storedModel, error) {
	return queryModels(ctx, q, "SELECT "+modelColumns+" FROM olp.provider_models WHERE provider_id=$1 ORDER BY upstream_model", providerID)
}

func enabledModels(ctx context.Context, q database.Queryer, providerID string) ([]storedModel, error) {
	return queryModels(ctx, q, "SELECT "+modelColumns+" FROM olp.provider_models WHERE provider_id=$1 AND enabled ORDER BY upstream_model", providerID)
}

func queryModels(ctx context.Context, q database.Queryer, query string, args ...any) ([]storedModel, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var models []storedModel
	for rows.Next() {
		m, err := scanModel(rows)
		if err != nil {
			return nil, err
		}
		models = append(models, m)
	}
	return models, rows.Err()
}

type capabilityReply struct {
	connection.Capability
	Source      string     `json:"source"`
	CertifiedAt *time.Time `json:"certified_at"`
	ToolCalls   bool       `json:"tool_calls"`
}

type modelReply struct {
	ID            string            `json:"id"`
	UpstreamModel string            `json:"upstream_model"`
	DisplayName   string            `json:"display_name"`
	Enabled       bool              `json:"enabled"`
	Capabilities  []capabilityReply `json:"capabilities"`
	DiscoveredAt  *time.Time        `json:"discovered_at"`
}

func (m storedModel) reply() modelReply {
	capabilities := make([]capabilityReply, len(m.Capabilities))
	for i, c := range m.Capabilities {
		capabilities[i] = capabilityReply{Capability: c.Capability, Source: c.Source, CertifiedAt: c.CertifiedAt, ToolCalls: c.ToolCalls}
	}
	return modelReply{ID: m.ID, UpstreamModel: m.UpstreamModel, DisplayName: m.DisplayName, Enabled: m.Enabled, Capabilities: capabilities, DiscoveredAt: m.DiscoveredAt}
}

func publishedModelReply(m routing.RevisionModel) modelReply {
	capabilities := make([]capabilityReply, len(m.Capabilities))
	for i, c := range m.Capabilities {
		capabilities[i] = capabilityReply{Capability: connection.Capability{Operation: c.Operation, Surface: c.Surface, Mode: c.Mode}, Source: c.Source, CertifiedAt: c.CertifiedAt, ToolCalls: c.ToolCalls}
	}
	return modelReply{ID: m.ID, UpstreamModel: m.UpstreamModel, DisplayName: m.DisplayName, Enabled: true, Capabilities: capabilities}
}

func modelID(m modelReply) string { return m.ID }
