package release

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/routing"
)

func PluginColumn(alias string) string {
	return "(SELECT pl.manifest FROM olp.plugins pl WHERE " + alias + ".configuration->>'kind'='plugin' AND pl.digest=" + alias + ".configuration->>'profile_revision')"
}

func readMCPServers(ctx context.Context, tx pgx.Tx) ([]routing.MCPServer, error) {
	rows, err := tx.Query(ctx, `SELECT s.id::text,s.project_id::text,v.id::text,v.endpoint,s.transport,v.protocol_version,v.digest,s.credential_id::text,v.tools,v.unit_price::text,v.tool_prices,s.calls_per_minute,s.max_concurrency,s.per_key_calls_per_minute,s.per_key_max_concurrency,v.oauth,v.delegation,v.stdio,v.openapi FROM olp.mcp_servers s JOIN olp.mcp_server_revisions v ON v.id=s.latest_revision_id WHERE s.enabled AND s.retired_at IS NULL ORDER BY s.id LIMIT $1`, routing.MaxMCPServers+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []routing.MCPServer
	for rows.Next() {
		var server routing.MCPServer
		if err = rows.Scan(&server.ID, &server.ProjectID, &server.RevisionID, &server.Endpoint, &server.Transport, &server.Protocol, &server.Digest, &server.CredentialID, &server.Tools, &server.UnitPrice, &server.ToolPrices, &server.CallsPerMinute, &server.MaxConcurrency, &server.PerKeyCallsPerMinute, &server.PerKeyMaxConcurrency, &server.OAuth, &server.Delegation, &server.Stdio, &server.OpenAPI); err != nil {
			return nil, err
		}
		out = append(out, server)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > routing.MaxMCPServers {
		return nil, errors.New("too many MCP servers for one release")
	}
	return out, nil
}

// CheckRouteFidelity fences a strict admission against the published route.
// Release installation is asynchronous and can fail independently of authority
// refresh. A last-known-good strict reader must not bypass a newer transformed
// revision's redaction policy. Requests admitted before publication retain their
// pinned contract; each new admission checks the database and fails closed.
func (m *Manager) CheckRouteFidelity(ctx context.Context, route routing.Route) error {
	if !route.Fidelity.Strict() {
		return nil
	}
	var allowed bool
	err := m.pool.QueryRow(ctx, `SELECT EXISTS (
 SELECT 1 FROM olp.routes r JOIN olp.route_revisions v ON v.id=r.latest_revision_id
 WHERE r.id=$1 AND r.slug=$2 AND r.state='active' AND v.fidelity->>'mode'='strict'
 )`, route.ID, route.Slug).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return errors.New("published route no longer permits strict admission")
	}
	return nil
}
