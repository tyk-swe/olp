import { expect, it } from 'vitest';
import { json, problem, route, serve } from '#lib/session/test/transport.js';
import * as api from './activityApi.js';

it('keeps project, key and cursor filters on execution history and omits blank filters', async () => {
  const page = async (
    path: string,
    call: () => Promise<unknown>,
    query: Record<string, string>,
    reply: unknown,
    expected: unknown
  ) => {
    serve((request) => {
      route(request, 'GET', path);
      expect(Object.fromEntries(new URL(request.url).searchParams)).toEqual(query);
      return json(reply);
    });
    expect(await call()).toEqual(expected);
  };

  await page(
    '/api/v1/mcp-tool-calls',
    () => api.listToolCalls('project-a', 'key-a', 'after-a'),
    { project_id: 'project-a', api_key_id: 'key-a', cursor: 'after-a', limit: '50' },
    { items: [{ id: 'attempt-a' }], next_cursor: 'after-b' },
    { items: [{ id: 'attempt-a' }], nextCursor: 'after-b' }
  );
  await page(
    '/api/v1/mcp-tool-calls',
    () => api.listToolCalls('', ''),
    { limit: '50' },
    { items: [], next_cursor: null },
    { items: [], nextCursor: null }
  );
  await page(
    '/api/v1/execution-debits',
    () => api.listExposures('key-a', 'after-a'),
    { api_key_id: 'key-a', cursor: 'after-a', limit: '50' },
    { items: [{ id: 'debit-a' }], next_cursor: 'after-b' },
    { items: [{ id: 'debit-a' }], nextCursor: 'after-b' }
  );
  await page(
    '/api/v1/execution-debits',
    () => api.listExposures(''),
    { limit: '50' },
    { items: [], next_cursor: null },
    { items: [], nextCursor: null }
  );
});

it('resolves an unknown call with exact amounts, evidence and a stable retry identity', async () => {
  const body = {
    outcome: 'settled' as const,
    evidence_digest: 'a'.repeat(64),
    observed_cost: '0.123456789012',
    observed_charge: '2.000000000001'
  };
  serve(async (request) => {
    route(request, 'POST', '/api/v1/mcp-tool-calls/call/resolve');
    expect(request.headers.get('Idempotency-Key')).toBe('resolve-intent');
    expect(await request.json()).toEqual(body);
    return json({ id: 'call', status: 'settled', observed_cost: body.observed_cost, remaining_cost: '0' });
  });

  expect(await api.resolveToolCall('call', body, 'resolve-intent')).toMatchObject({
    status: 'settled',
    observed_cost: body.observed_cost,
    remaining_cost: '0'
  });

  serve(() => problem(409, 'Evidence conflicts with the recorded resolution'));
  await expect(api.resolveToolCall('call', body, 'resolve-intent')).rejects.toMatchObject({ problem: { status: 409 } });
});
