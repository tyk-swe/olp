import { expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import * as api from './serverApi';

const id = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607';
const server: api.MCPServer = {
  id,
  project_id: 'project-a',
  name: 'Tools',
  transport: 'streamable_http',
  endpoint: 'https://tools.example.test/mcp',
  enabled: true,
  has_credential: false,
  etag: 'before',
  revision_id: 'revision-a',
  revision: 1,
  certified_at: '2026-10-22T00:00:00Z',
  retired_at: null,
  oauth: null,
  delegation: null,
  unit_price: null,
  tool_prices: {},
  calls_per_minute: 60,
  max_concurrency: 8,
  per_key_calls_per_minute: 60,
  per_key_max_concurrency: 8,
  catalog: { protocol_version: '2025-11-25', digest: 'digest-a', tools: [] }
};

it('collects mcp-servers pages without losing the cursor', async () => {
  serve((request) => {
    route(request, 'GET', '/api/v1/mcp-servers');
    const query = new URL(request.url).searchParams;
    expect(query.get('limit')).toBe('200');
    return query.has('cursor')
      ? json({ items: [{ id: 'second' }], next_cursor: null })
      : json({ items: [{ id: 'first' }], next_cursor: 'next-page' });
  });
  expect((await api.listServers()).map((item) => item.id)).toEqual([
    'first',
    'second'
  ]);
});

it('reads and conditionally replaces exactly one server, preserving all submitted authorization data', async () => {
  const input: api.MCPServerUpdate = {
    name: 'Updated',
    endpoint: server.endpoint,
    enabled: true,
    delegation: {
      issuer: 'https://issuer.example.test',
      audience: 'audience'
    },
    delegation_private_key: 'private-fixture',
    oauth: null
  };
  serve(async (request) => {
    route(request, request.method, `/api/v1/mcp-servers/${id}`);
    if (request.method === 'GET') return json(server);
    expect(request.method).toBe('PUT');
    expect(request.headers.get('If-Match')).toBe('"before"');
    expect(request.headers.get('Idempotency-Key')).toBe('server-write');
    expect(await request.json()).toEqual(input);
    return json({ ...server, name: input.name, etag: 'after' });
  });
  expect(await api.getServer(id)).toEqual(server);
  expect(await api.saveServer(server, input, 'server-write')).toEqual({
    ...server,
    name: 'Updated',
    etag: 'after'
  });
  serve(() => json({ status: 409, title: 'Write identity already used' }, 409));
  await expect(
    api.saveServer(server, input, 'server-write')
  ).rejects.toMatchObject({ problem: { status: 409 } });
});

it('previews a catalog without write identity and approves only the reviewed discovery', async () => {
  const preview: api.MCPCatalogPreview = {
    server_id: id,
    etag: 'before',
    revision_id: 'revision-a',
    revision: 1,
    saved_protocol_version: '2025-11-25',
    saved_digest: 'a'.repeat(64),
    discovered_protocol_version: '2025-11-25',
    discovered_digest: 'b'.repeat(64),
    added: [],
    removed: [],
    modified: [],
    toolsets: []
  };
  serve(async (request) => {
    const path = new URL(request.url).pathname;
    if (path.endsWith('/catalog-preview')) {
      route(request, 'POST', `/api/v1/mcp-servers/${id}/catalog-preview`);
      expect(request.headers.has('If-Match')).toBe(false);
      expect(request.headers.has('Idempotency-Key')).toBe(false);
      return json(preview);
    }
    route(request, 'POST', `/api/v1/mcp-servers/${id}/catalog-approval`);
    expect(request.headers.get('If-Match')).toBe('"before"');
    expect(request.headers.get('Idempotency-Key')).toBe('catalog-write');
    expect(await request.json()).toEqual({
      protocol_version: '2025-11-25',
      digest: 'b'.repeat(64)
    });
    return json({ ...server, revision: 2 });
  });
  expect(await api.previewServerCatalog(id)).toEqual(preview);
  expect(
    (await api.approveServerCatalog(preview, 'catalog-write')).revision
  ).toBe(2);
});
