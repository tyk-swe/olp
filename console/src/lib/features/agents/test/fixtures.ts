import type { Publication } from '#lib/features/agents/publications/publicationApi.js';
import type { MCPCatalogPreview, MCPServer } from '#lib/features/agents/servers/serverApi.js';

export const fixtureId = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607';

export function mcpServer(overrides: Partial<MCPServer> = {}): MCPServer {
  return {
    id: 'server',
    project_id: 'project',
    name: 'Original',
    transport: 'streamable_http',
    endpoint: 'https://tools.example.test/mcp',
    enabled: true,
    has_credential: false,
    etag: 'before',
    revision_id: 'revision',
    revision: 1,
    certified_at: '2026-01-01T00:00:00Z',
    retired_at: null,
    oauth: null,
    delegation: null,
    unit_price: null,
    tool_prices: {},
    calls_per_minute: 60,
    max_concurrency: 8,
    per_key_calls_per_minute: 60,
    per_key_max_concurrency: 8,
    catalog: { protocol_version: '2025-11-25', digest: 'fixture', tools: [] },
    ...overrides
  };
}

export function mcpCatalogPreview(overrides: Partial<MCPCatalogPreview> = {}): MCPCatalogPreview {
  return {
    server_id: 'server',
    etag: 'reviewed',
    revision_id: 'revision-1',
    revision: 1,
    saved_protocol_version: '2025-11-25',
    saved_digest: 'saved',
    discovered_protocol_version: '2025-11-25',
    discovered_digest: 'live',
    added: [],
    removed: [],
    modified: [],
    toolsets: [],
    ...overrides
  };
}

export function publication(overrides: Partial<Publication> = {}): Publication {
  return {
    id: fixtureId,
    project_id: 'project-a',
    name: 'Tools',
    kind: 'toolset',
    etag: 'before',
    revision_id: 'revision-a',
    retired: false,
    draft: { project_id: 'project-a', name: 'Tools', toolset: { tools: [] } },
    ...overrides
  };
}
