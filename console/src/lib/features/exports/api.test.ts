import { QueryClient } from '@tanstack/svelte-query';
import { expect, it, vi } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import {
  createCapturePolicy,
  createExportSink,
  deleteCapturePolicy,
  deleteExportSink,
  listCaptureSinkOptions,
  listExportSinkFocusDatasets,
  testExportSink,
  updateCaptureConfiguration,
  updateCapturePolicy,
  updateExportSink,
  type CapturePolicy,
  type CreateCapturePolicyInput,
  type CreateExportSinkInput,
  type ExportSink
} from './api';
import { observabilityKeys } from './api';
import { capturePolicy, exportSink, focusDataset } from './test/fixtures';

const dataset = focusDataset({ charge_date: '2026-10-01' });

it('loads one bounded dataset page and preserves its continuation', async () => {
  const cursor = 'older-date';
  const fetch = vi.fn(async (request: Request) => {
    route(request, 'GET', '/api/v1/observability/sinks/sink/focus-datasets');
    const url = new URL(request.url);
    expect(url.searchParams.get('limit')).toBe('50');
    expect(request.signal.aborted).toBe(false);
    return json({ items: [dataset], next_cursor: url.searchParams.has('cursor') ? null : cursor });
  });
  serve(fetch);
  const first = await listExportSinkFocusDatasets('sink');
  expect(first).toEqual({ items: [dataset], nextCursor: cursor });
  expect(fetch).toHaveBeenCalledTimes(1);
  const last = await listExportSinkFocusDatasets('sink', first.nextCursor!);
  expect(new URL(fetch.mock.calls[1][0].url).searchParams.get('cursor')).toBe(cursor);
  expect(last).toEqual({ items: [dataset], nextCursor: null });
  expect(fetch).toHaveBeenCalledTimes(2);
});

it('caches dataset pages independently for each sink and cursor', async () => {
  const client = new QueryClient();
  const load = (sink: string, cursor?: string) =>
    client.fetchQuery({
      queryKey: observabilityKeys.focusDatasets(sink, cursor),
      queryFn: async () => ({ sink, cursor }),
      staleTime: Infinity
    });
  try {
    expect(await load('first')).toEqual({ sink: 'first', cursor: undefined });
    expect(await load('first', 'older')).toEqual({ sink: 'first', cursor: 'older' });
    expect(await load('second')).toEqual({ sink: 'second', cursor: undefined });
    expect(await load('first')).toEqual({ sink: 'first', cursor: undefined });
  } finally {
    client.clear();
  }
});

const sinkInput: CreateExportSinkInput = {
  name: 'Delivery',
  type: 'https',
  destination: 'https://example.test/events',
  streams: ['audit'],
  format: 'json'
};
const policyInput: CreateCapturePolicyInput = {
  sink: 'sink-1',
  sample_ratio: '0.5',
  include: ['input'],
  max_bytes: 1024
};
const sink: ExportSink = exportSink({ ...sinkInput, export_sink_id: 'sink-1', etag: 'revision-1' });
const policy: CapturePolicy = capturePolicy({ ...policyInput, id: 'policy-1', etag: 'revision-1' });
const capture = { enabled: false, etag: 'revision-1' };

type MutationCase = {
  name: string;
  method: string;
  path: string;
  requestId: string | null;
  etag: string | null;
  body: unknown;
  reply: object | null;
  run: () => Promise<unknown>;
};

const mutation = (
  name: string,
  method: string,
  path: string,
  requestId: string | null,
  etag: string | null,
  body: unknown,
  reply: object | null,
  run: MutationCase['run']
): MutationCase => ({ name, method, path, requestId, etag, body, reply, run });

it.each([
  mutation('create export sink', 'POST', '/api/v1/observability/sinks', 'request-1', null, sinkInput, sink, () =>
    createExportSink(sinkInput, 'request-1')
  ),
  mutation(
    'update export sink',
    'PATCH',
    '/api/v1/observability/sinks/sink-1',
    null,
    '"revision-1"',
    { enabled: false },
    { ...sink, enabled: false },
    () => updateExportSink(sink, { enabled: false })
  ),
  mutation('delete export sink', 'DELETE', '/api/v1/observability/sinks/sink-1', null, '"revision-1"', null, null, () =>
    deleteExportSink(sink)
  ),
  mutation(
    'create capture policy',
    'POST',
    '/api/v1/observability/capture-policies',
    'request-2',
    null,
    policyInput,
    policy,
    () => createCapturePolicy(policyInput, 'request-2')
  ),
  mutation(
    'update capture policy',
    'PATCH',
    '/api/v1/observability/capture-policies/policy-1',
    null,
    '"revision-1"',
    { enabled: false },
    { ...policy, enabled: false },
    () => updateCapturePolicy(policy, { enabled: false })
  ),
  mutation(
    'delete capture policy',
    'DELETE',
    '/api/v1/observability/capture-policies/policy-1',
    null,
    '"revision-1"',
    null,
    null,
    () => deleteCapturePolicy(policy)
  ),
  mutation(
    'update capture switch',
    'PATCH',
    '/api/v1/observability/capture',
    null,
    '"revision-1"',
    { enabled: true },
    { ...capture, enabled: true },
    () => updateCaptureConfiguration(capture, { enabled: true })
  )
])(
  'sends the request identity and revision for a $name',
  async ({ method, path, requestId, etag, body, reply, run }) => {
    serve(async (request) => {
      route(request, method, path);
      expect(request.headers.get('Idempotency-Key')).toBe(requestId);
      expect(request.headers.get('If-Match')).toBe(etag);
      expect(method === 'DELETE' ? null : await request.json()).toEqual(body);
      return reply ? json(reply) : new Response(null, { status: 204 });
    });

    if (reply) await expect(run()).resolves.toEqual(reply);
    else await expect(run()).resolves.toBeUndefined();
  }
);

it('handles an empty set of capture sink options', async () => {
  serve(async (request) => {
    route(request, 'GET', '/api/v1/observability/capture-sinks');
    return json({});
  });
  await expect(listCaptureSinkOptions()).resolves.toEqual([]);
});

it('sends a synchronous test request for an export sink and forwards AbortSignal', async () => {
  const controller = new AbortController();
  let sent: Request | undefined;
  serve(async (request) => {
    route(request, 'POST', '/api/v1/observability/sinks/sink-1/test');
    sent = request;
    return json({ status: 'delivered', duration_ms: 19 });
  });
  await expect(testExportSink('sink-1', controller.signal)).resolves.toEqual({ status: 'delivered', duration_ms: 19 });
  expect(sent?.signal.aborted).toBe(false);
  controller.abort();
  expect(sent?.signal.aborted).toBe(true);
});
