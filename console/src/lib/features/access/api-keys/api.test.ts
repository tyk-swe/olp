import { describe, expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { createApiKey, revokeApiKey, rotateApiKey, updateApiKey } from './api';
import { apiKey, runtimeGeneration } from './test/fixtures';

const key = apiKey();
const input = { name: key.name, allowed_routes: ['route-a'] };
const secret = {
  id: key.id,
  lookup_id: key.lookup_id,
  secret: 'one-time-secret',
  runtime_generation: runtimeGeneration
};
const mutation = { etag: 'next-version', runtime_generation: runtimeGeneration };

type MutationCase = {
  readonly name: string;
  readonly operation: string;
  readonly body?: unknown;
  readonly headers: Record<string, string>;
  readonly reply: object;
  readonly expected: unknown;
  readonly run: () => Promise<unknown>;
};

const cases: MutationCase[] = [
  {
    name: 'creates a key',
    operation: 'POST /api/v1/api-keys',
    body: input,
    headers: { 'Idempotency-Key': 'create-request' },
    reply: secret,
    expected: secret,
    run: () => createApiKey(input, 'create-request')
  },
  {
    name: 'updates a key',
    operation: `PATCH /api/v1/api-keys/${key.id}`,
    body: { name: 'Renamed' },
    headers: { 'If-Match': `"${key.etag}"` },
    reply: mutation,
    expected: mutation,
    run: () => updateApiKey(key, { name: 'Renamed' })
  },
  {
    name: 'rotates a key',
    operation: `POST /api/v1/api-keys/${key.id}/rotate`,
    body: { overlap_seconds: 60 },
    headers: { 'If-Match': `"${key.etag}"`, 'Idempotency-Key': 'rotate-request' },
    reply: { ...secret, etag: 'next-version' },
    expected: { ...secret, etag: 'next-version' },
    run: () => rotateApiKey(key, 60, 'rotate-request')
  },
  {
    name: 'revokes a key',
    operation: `POST /api/v1/api-keys/${key.id}/revoke`,
    headers: { 'If-Match': `"${key.etag}"`, 'Idempotency-Key': 'revoke-request' },
    reply: mutation,
    expected: undefined,
    run: () => revokeApiKey(key, 'revoke-request')
  }
];

describe('API key management', () => {
  it.each(cases)('$name sends its mutation headers', async (mutationCase) => {
    const requested = vi.fn(async (request: Request) => {
      for (const [header, value] of Object.entries(mutationCase.headers)) {
        expect(request.headers.get(header)).toBe(value);
      }
      if ('body' in mutationCase) expect(await request.json()).toEqual(mutationCase.body);
      return mutationCase.reply;
    });
    serve(routes({ [mutationCase.operation]: requested }), ['configure']);

    await expect(mutationCase.run()).resolves.toEqual(mutationCase.expected);
    expect(requested).toHaveBeenCalledOnce();
  });
});
