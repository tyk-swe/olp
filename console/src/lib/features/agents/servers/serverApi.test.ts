import { expect, it, vi } from 'vitest';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import * as api from './serverApi.js';
import { mcpCatalogPreview, mcpServer } from '#lib/features/agents/test/fixtures.js';

const server = mcpServer({
  project_id: 'project-a',
  name: 'Tools',
  revision_id: 'revision-a',
  certified_at: '2026-10-22T00:00:00Z',
  catalog: { protocol_version: '2025-11-25', digest: 'digest-a', tools: [] }
});

it('preserves server authorization data and applies write identity only to conditional mutations', async () => {
  const input: api.MCPServerUpdate = {
    name: 'Updated',
    endpoint: server.endpoint,
    enabled: true,
    delegation: { issuer: 'https://issuer.example.test', audience: 'audience' },
    delegation_private_key: 'private-fixture',
    oauth: null
  };
  const preview = mcpCatalogPreview({
    server_id: server.id,
    etag: server.etag,
    revision_id: server.revision_id,
    saved_digest: 'a'.repeat(64),
    discovered_digest: 'b'.repeat(64)
  });
  const writes = vi.fn();
  serve(
    routes({
      'GET /api/v1/mcp-servers/server': server,
      'PUT /api/v1/mcp-servers/server': async (request) => {
        writes({
          ifMatch: request.headers.get('If-Match'),
          idempotency: request.headers.get('Idempotency-Key'),
          body: await request.json()
        });
        return json({ ...server, name: input.name, etag: 'after' });
      },
      'POST /api/v1/mcp-servers/server/catalog-preview': (request) => {
        writes({ ifMatch: request.headers.get('If-Match'), idempotency: request.headers.get('Idempotency-Key') });
        return json(preview);
      },
      'POST /api/v1/mcp-servers/server/catalog-approval': async (request) => {
        writes({
          ifMatch: request.headers.get('If-Match'),
          idempotency: request.headers.get('Idempotency-Key'),
          body: await request.json()
        });
        return json({ ...server, revision: 2 });
      }
    })
  );

  expect(await api.getServer(server.id)).toEqual(server);
  expect(await api.saveServer(server, input, 'server-write')).toEqual({ ...server, name: 'Updated', etag: 'after' });
  expect(await api.previewServerCatalog(server.id)).toEqual(preview);
  expect((await api.approveServerCatalog(preview, 'catalog-write')).revision).toBe(2);
  expect(writes.mock.calls).toEqual([
    [{ ifMatch: '"before"', idempotency: 'server-write', body: input }],
    [{ ifMatch: null, idempotency: null }],
    [
      {
        ifMatch: '"before"',
        idempotency: 'catalog-write',
        body: { protocol_version: '2025-11-25', digest: 'b'.repeat(64) }
      }
    ]
  ]);

  serve(() => problem(409, 'Write identity already used'));
  await expect(api.saveServer(server, input, 'server-write')).rejects.toMatchObject({ problem: { status: 409 } });
});
