import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { ApiProblem } from '#lib/management/http.js';
import { listPublications } from '#lib/domain/publications/api.js';
import * as api from './api';
import * as grantApi from './grants/api';

const id = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607';
const publication: api.Publication = {
  id,
  project_id: 'project-a',
  name: 'Tools',
  kind: 'toolset',
  etag: 'before',
  revision_id: 'revision-a',
  retired: false,
  draft: { project_id: 'project-a', name: 'Tools', toolset: { tools: [] } }
};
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

describe('publication HTTP contracts', () => {
  it.each(['toolsets', 'agents', 'prompts'] as const)(
    'reads every %s page and the selected revision',
    async (kind) => {
      serve((request) => {
        const url = new URL(request.url);
        if (url.pathname.endsWith('/revisions/revision-b')) {
          route(request, 'GET', `/api/v1/${kind}/${id}/revisions/revision-b`);
          return json({ revision_id: 'revision-b' });
        }
        if (url.pathname.endsWith(id)) {
          route(request, 'GET', `/api/v1/${kind}/${id}`);
          return json(publication);
        }
        route(request, 'GET', `/api/v1/${kind}`);
        expect(url.searchParams.get('limit')).toBe('200');
        const cursor = url.searchParams.get('cursor');
        expect([null, 'next-page']).toContain(cursor);
        return cursor === null
          ? json({ items: [publication], next_cursor: 'next-page' })
          : json({
              items: [{ ...publication, id: 'second' }],
              next_cursor: null
            });
      });
      expect((await listPublications(kind)).map((item) => item.id)).toEqual([
        id,
        'second'
      ]);
      expect(await api.getPublication(kind, id)).toEqual(publication);
      expect(await api.getRevision(kind, id, 'revision-b')).toEqual({
        revision_id: 'revision-b'
      });
    }
  );

  it.each(['toolsets', 'agents', 'prompts'] as const)(
    'creates, updates, publishes and retires %s with the correct write identity',
    async (kind) => {
      const input: api.Draft = { project_id: 'project-a', name: 'Changed' };
      serve(async (request) => {
        const path = new URL(request.url).pathname;
        expect(request.headers.get('Idempotency-Key')).toBe('write-identity');
        if (request.method === 'POST' && path === `/api/v1/${kind}`) {
          route(request, 'POST', path);
          expect(request.headers.has('If-Match')).toBe(false);
          expect(await request.json()).toEqual(input);
          return json(publication, 201);
        }
        expect(request.headers.get('If-Match')).toBe('"before"');
        if (path.endsWith('/publish')) {
          route(request, 'POST', `/api/v1/${kind}/${id}/publish`);
          return json({ ...publication, revision_id: 'published' });
        }
        route(request, request.method, `/api/v1/${kind}/${id}`);
        if (request.method === 'PUT') {
          expect(await request.json()).toEqual(input);
          return json({ ...publication, name: input.name });
        }
        expect(request.method).toBe('DELETE');
        return new Response(null, { status: 204 });
      });
      expect(
        await api.savePublication(kind, null, input, 'write-identity')
      ).toEqual(publication);
      expect(
        (await api.savePublication(kind, publication, input, 'write-identity'))
          .name
      ).toBe('Changed');
      expect(
        (await api.publish(kind, publication, 'write-identity')).revision_id
      ).toBe('published');
      await expect(
        api.retire(kind, publication, 'write-identity')
      ).resolves.toBeUndefined();
    }
  );

  it('updates the selected prompt label and preserves write refusals', async () => {
    serve(async (request) => {
      route(request, 'PUT', `/api/v1/prompts/${id}/labels/staging`);
      expect(request.headers.get('If-Match')).toBe('"before"');
      expect(request.headers.get('Idempotency-Key')).toBe('label-write');
      expect(await request.json()).toEqual({ revision_id: 'pinned' });
      return json(publication);
    });
    expect(
      await api.setLabel(publication, 'staging', 'pinned', 'label-write')
    ).toEqual(publication);
    serve(() =>
      json(
        {
          title: 'Changed elsewhere',
          detail: 'Refresh before changing this resource',
          status: 412
        },
        412
      )
    );
    await expect(
      api.setLabel(publication, 'production', 'pinned', 'label-write')
    ).rejects.toMatchObject({
      problem: { status: 412 },
      message: 'Refresh before changing this resource'
    });
    await expect(
      api.retire('prompts', publication, 'retire-write')
    ).rejects.toBeInstanceOf(ApiProblem);
  });
});

describe('server and execution HTTP contracts', () => {
  it.each([
    ['mcp-servers', api.listServers],
    ['mcp-user-grants', grantApi.listMCPGrants]
  ] as const)(
    'collects %s pages without losing the cursor',
    async (collection, list) => {
      serve((request) => {
        route(request, 'GET', `/api/v1/${collection}`);
        const query = new URL(request.url).searchParams;
        expect(query.get('limit')).toBe('200');
        return query.has('cursor')
          ? json({ items: [{ id: 'second' }], next_cursor: null })
          : json({ items: [{ id: 'first' }], next_cursor: 'next-page' });
      });
      expect((await list()).map((item) => item.id)).toEqual([
        'first',
        'second'
      ]);
    }
  );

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
    serve(() =>
      json({ status: 409, title: 'Write identity already used' }, 409)
    );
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

  it('keeps project, key and cursor filters on execution history and omits blank filters', async () => {
    serve((request) => {
      route(request, 'GET', '/api/v1/mcp-tool-calls');
      expect(Object.fromEntries(new URL(request.url).searchParams)).toEqual({
        project_id: 'project-a',
        api_key_id: 'key-a',
        cursor: 'after-a',
        limit: '50'
      });
      return json({ items: [{ id: 'attempt-a' }], next_cursor: 'after-b' });
    });
    expect(await api.listToolCalls('project-a', 'key-a', 'after-a')).toEqual({
      items: [{ id: 'attempt-a' }],
      nextCursor: 'after-b'
    });
    serve((request) => {
      route(request, 'GET', '/api/v1/mcp-tool-calls');
      expect(Object.fromEntries(new URL(request.url).searchParams)).toEqual({
        limit: '50'
      });
      return json({ items: [], next_cursor: null });
    });
    expect(await api.listToolCalls('', '')).toEqual({
      items: [],
      nextCursor: null
    });
    serve((request) => {
      route(request, 'GET', '/api/v1/execution-debits');
      expect(Object.fromEntries(new URL(request.url).searchParams)).toEqual({
        api_key_id: 'key-a',
        cursor: 'after-a',
        limit: '50'
      });
      return json({ items: [{ id: 'debit-a' }], next_cursor: 'after-b' });
    });
    expect(await api.listExposures('key-a', 'after-a')).toEqual({
      items: [{ id: 'debit-a' }],
      nextCursor: 'after-b'
    });
    serve((request) => {
      expect(Object.fromEntries(new URL(request.url).searchParams)).toEqual({
        limit: '50'
      });
      return json({ items: [], next_cursor: null });
    });
    expect(await api.listExposures('')).toEqual({
      items: [],
      nextCursor: null
    });
  });
});

describe('personal grant HTTP journey', () => {
  it('binds enrollment, browser and device continuation to their original identities', async () => {
    serve(async (request) => {
      route(request, 'POST', '/api/v1/mcp-servers/server-a/grant-enrollments');
      expect(await request.json()).toEqual({ api_key_id: 'key-a' });
      return json({
        enrollment_id: 'enrollment-a',
        url: '/agents/grants#enrollment-a.token',
        expires_at: 'expires'
      });
    });
    expect(
      (await grantApi.startMCPGrant('server-a', 'key-a')).enrollment_id
    ).toBe('enrollment-a');
    serve(async (request) => {
      route(request, 'POST', '/api/v1/mcp-grant-enrollments/claim');
      expect(await request.json()).toEqual({
        enrollment_id: 'enrollment-a',
        handoff_token: 'token'
      });
      return json({ state: 'pending', enrollment: { id: 'enrollment-a' } });
    });
    expect((await grantApi.claimMCPGrant('enrollment-a', 'token')).state).toBe(
      'pending'
    );
    for (const flow of ['authorization_code', 'device_code'] as const) {
      serve(async (request) => {
        route(
          request,
          'POST',
          '/api/v1/mcp-grant-enrollments/enrollment-a/authorize'
        );
        expect(await request.json()).toEqual({ flow });
        return json({
          state: 'pending',
          authorization_url: `https://identity.example.test/${flow}`
        });
      });
      expect(
        (await grantApi.authorizeMCPGrant('enrollment-a', flow))
          .authorization_url
      ).toBe(`https://identity.example.test/${flow}`);
    }
    serve(async (request) => {
      route(
        request,
        'POST',
        '/api/v1/mcp-grant-enrollments/enrollment-a/complete'
      );
      expect(await request.json()).toEqual({
        code: 'one-use-code',
        state: 'exact-state'
      });
      return json({ state: 'active' });
    });
    expect(
      (
        await grantApi.completeMCPGrant(
          'enrollment-a',
          'one-use-code',
          'exact-state'
        )
      ).state
    ).toBe('active');
    serve((request) => {
      route(request, 'POST', '/api/v1/mcp-grant-enrollments/enrollment-a/poll');
      expect(request.body).toBeNull();
      return json({ state: 'denied' });
    });
    expect((await grantApi.pollMCPGrant('enrollment-a')).state).toBe('denied');
    serve((request) => {
      route(request, 'DELETE', '/api/v1/mcp-user-grants/grant-a');
      return json({ state: 'revoked' });
    });
    expect(await grantApi.revokeMCPGrant('grant-a')).toEqual({
      state: 'revoked'
    });
  });

  it('rejects invalid links in grant completion and poll responses', async () => {
    serve(() => json({ state: 'pending', authorization_url: '/authorize' }));
    await expect(
      grantApi.completeMCPGrant('enrollment-a', 'code', 'state')
    ).rejects.toMatchObject({ problem: { status: 502 } });

    serve(() =>
      json({
        state: 'pending',
        device: { verification_url: 'ftp://identity.example.test/device' }
      })
    );
    await expect(grantApi.pollMCPGrant('enrollment-a')).rejects.toMatchObject({
      problem: { status: 502 }
    });
  });

  it('propagates one-use, foreign-user and provider refusals instead of returning successful standing', async () => {
    serve(() => json({ status: 409, title: 'Enrollment already used' }, 409));
    await expect(grantApi.claimMCPGrant('used', 'token')).rejects.toMatchObject(
      {
        problem: { status: 409 }
      }
    );
    serve(() =>
      json({ status: 403, title: 'Enrollment belongs to another user' }, 403)
    );
    await expect(
      grantApi.completeMCPGrant('foreign', 'code', 'state')
    ).rejects.toMatchObject({ problem: { status: 403 } });
    serve(() => json({ status: 422, title: 'Authorization refused' }, 422));
    await expect(grantApi.pollMCPGrant('denied')).rejects.toMatchObject({
      problem: { status: 422 }
    });
    await expect(grantApi.revokeMCPGrant('foreign')).rejects.toBeInstanceOf(
      ApiProblem
    );
    await expect(
      grantApi.authorizeMCPGrant('foreign', 'device_code')
    ).rejects.toBeInstanceOf(ApiProblem);
    await expect(
      grantApi.startMCPGrant('foreign', 'key')
    ).rejects.toBeInstanceOf(ApiProblem);
  });
});

it('resolves an unknown call with exact amounts, evidence and a stable retry identity', async () => {
  const body = {
    outcome: 'settled' as const,
    evidence_digest: 'a'.repeat(64),
    observed_cost: '0.123456789012',
    observed_charge: '2.000000000001'
  };
  serve(async (request) => {
    route(request, 'POST', `/api/v1/mcp-tool-calls/${id}/resolve`);
    expect(request.headers.get('Idempotency-Key')).toBe('resolve-intent');
    expect(await request.json()).toEqual(body);
    return json({
      id,
      status: 'settled',
      observed_cost: body.observed_cost,
      observed_charge: body.observed_charge,
      remaining_cost: '0',
      remaining_charge: '0'
    });
  });
  expect(await api.resolveToolCall(id, body, 'resolve-intent')).toMatchObject({
    status: 'settled',
    remaining_cost: '0',
    observed_cost: body.observed_cost
  });
  serve(() =>
    json(
      { title: 'Evidence conflicts with the recorded resolution', status: 409 },
      409
    )
  );
  await expect(
    api.resolveToolCall(id, body, 'resolve-intent')
  ).rejects.toMatchObject({ problem: { status: 409 } });
});

it('fetches remote task state and cancels through the pinned task operations', async () => {
  const responses = {
    GET: { id, status: { state: 'working' } },
    POST: { id, status: { state: 'canceled' } }
  };
  serve((request) => {
    const cancel = request.method === 'POST';
    route(
      request,
      cancel ? 'POST' : 'GET',
      `/api/v1/a2a-tasks/${id}/${cancel ? 'cancel' : 'remote'}`
    );
    return json(cancel ? responses.POST : responses.GET);
  });
  expect(await api.getRemoteTask(id)).toEqual(responses.GET);
  expect(await api.cancelRemoteTask(id)).toEqual(responses.POST);
  serve(() => json({ title: 'Remote unavailable', status: 502 }, 502));
  await expect(api.cancelRemoteTask(id)).rejects.toMatchObject({
    problem: { status: 502 }
  });
});

it('returns publication receipts after the captured command commits', async () => {
  const observed = { id, etag: publication.etag };
  const input = { ...publication.draft, name: 'Saved command' };
  const committed = { ...publication, name: input.name, etag: 'committed' };
  serve(async (request) => {
    route(request, 'PUT', `/api/v1/toolsets/${id}`);
    expect(request.headers.get('If-Match')).toBe('"before"');
    expect(request.headers.get('Idempotency-Key')).toBe('command-write');
    expect(await request.json()).toEqual(input);
    return json(committed);
  });
  const receipt = await api.executePublication(
    { action: 'update', kind: 'toolsets', observed, input },
    'command-write'
  );
  expect(receipt).toMatchObject({ kind: 'updated', publication: committed });
  serve((request) => {
    route(request, 'DELETE', `/api/v1/toolsets/${id}`);
    expect(request.headers.get('If-Match')).toBe('"committed"');
    return new Response(null, { status: 204 });
  });
  expect(
    await api.executePublication(
      {
        action: 'retire',
        kind: 'toolsets',
        observed: { id, etag: committed.etag }
      },
      'retirement-write'
    )
  ).toMatchObject({ kind: 'retired', id });
});

describe('MCP executable HTTP contracts', () => {
  const native: api.MCPExecutablePermission = {
    name: 'fixture-mcp',
    digest: 'fedcba9876543210',
    permitted: false,
    size_bytes: 4
  };

  it('lists, reviews, permits and revokes native MCP executables', async () => {
    const controller = new AbortController();
    serve((request) => {
      route(request, 'GET', '/api/v1/mcp-executables');
      return json({ enabled: true, items: [native] });
    });
    expect(await api.listMCPExecutables(controller.signal)).toEqual({
      enabled: true,
      items: [native]
    });

    serve((request) => {
      route(request, 'POST', `/api/v1/mcp-executables/${native.name}/review`);
      expect(request.body).toBeNull();
      return json(native);
    });
    expect(await api.reviewMCPExecutable(native.name)).toEqual(native);

    serve(async (request) => {
      route(request, 'POST', `/api/v1/mcp-executables/${native.name}/permit`);
      expect(await request.json()).toEqual({
        digest: native.digest,
        acknowledge_risk: true
      });
      return json({ ...native, permitted: true });
    });
    expect((await api.permitMCPExecutable(native)).permitted).toBe(true);

    serve((request) => {
      route(
        request,
        'DELETE',
        `/api/v1/mcp-executables/${native.name}/permissions/${native.digest}`
      );
      return new Response(null, { status: 204 });
    });
    await expect(api.revokeMCPExecutable(native)).resolves.toBeUndefined();

    serve(() => json({ status: 428, title: 'Authenticate again' }, 428));
    const error = await api
      .permitMCPExecutable(native)
      .catch((cause: unknown) => cause);
    expect(api.needsReauthentication(error)).toBe(true);
    expect(api.needsReauthentication(new Error('offline'))).toBe(false);
  });
});
