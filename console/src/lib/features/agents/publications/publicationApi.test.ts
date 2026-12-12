import { expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import * as api from './publicationApi.js';
import { fixtureId, publication } from '#lib/features/agents/test/fixtures.js';

const input: api.Draft = { project_id: 'project-a', name: 'Changed' };
const observed = { id: fixtureId, etag: publication().etag };

type WriteCase = {
  readonly name: string;
  readonly command: api.PublicationCommand;
  readonly method: string;
  readonly path: string;
  readonly ifMatch: string | null;
  readonly body?: unknown;
  readonly status?: number;
  readonly receipt: unknown;
};

const updatedReceipt = {
  kind: 'updated',
  publication: publication(),
  notice: 'Draft saved. Publication is a separate action.'
};
const changedReceipt = { ...updatedReceipt, notice: 'Publication configuration updated.' };
const writeCases: readonly WriteCase[] = [
  {
    name: 'create',
    command: { action: 'create', kind: 'toolsets', input },
    method: 'POST',
    path: '/api/v1/toolsets',
    ifMatch: null,
    body: input,
    receipt: updatedReceipt
  },
  {
    name: 'update',
    command: { action: 'update', kind: 'toolsets', observed, input },
    method: 'PUT',
    path: `/api/v1/toolsets/${fixtureId}`,
    ifMatch: '"before"',
    body: input,
    receipt: updatedReceipt
  },
  {
    name: 'publish',
    command: { action: 'publish', kind: 'toolsets', observed },
    method: 'POST',
    path: `/api/v1/toolsets/${fixtureId}/publish`,
    ifMatch: '"before"',
    receipt: changedReceipt
  },
  {
    name: 'retire',
    command: { action: 'retire', kind: 'toolsets', observed },
    method: 'DELETE',
    path: `/api/v1/toolsets/${fixtureId}`,
    ifMatch: '"before"',
    status: 204,
    receipt: { kind: 'retired', id: fixtureId, notice: 'Publication configuration updated.' }
  },
  {
    name: 'label',
    command: { action: 'label', observed, label: 'staging', revision: 'pinned' },
    method: 'PUT',
    path: `/api/v1/prompts/${fixtureId}/labels/staging`,
    ifMatch: '"before"',
    body: { revision_id: 'pinned' },
    receipt: changedReceipt
  }
];

it.each(writeCases)('executes a $name publication command with its write identity', async (write) => {
  serve(async (request) => {
    route(request, write.method, write.path);
    expect(request.headers.get('If-Match')).toBe(write.ifMatch);
    expect(request.headers.get('Idempotency-Key')).toBe('write-identity');
    if (write.body === undefined) expect(await request.text()).toBe('');
    else expect(await request.json()).toEqual(write.body);
    return write.status === 204 ? new Response(null, { status: 204 }) : json(publication(), write.status);
  });

  expect(await api.executePublication(write.command, 'write-identity')).toEqual(write.receipt);
});

it.each(['toolsets', 'agents', 'prompts'] as const)('updates %s at their publication collection', async (kind) => {
  serve(async (request) => {
    route(request, 'PUT', `/api/v1/${kind}/${fixtureId}`);
    expect(await request.json()).toEqual(input);
    return json(publication());
  });

  await expect(
    api.executePublication({ action: 'update', kind, observed, input }, 'write-identity')
  ).resolves.toMatchObject({ kind: 'updated' });
});
