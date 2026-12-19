import { describe, expect, it, vi } from 'vitest';
import type { Validation } from '#lib/editing/validation.js';
import { prepareAgentRequest, ResourceRequestError, runAgentRequest } from './lifecycle';
import { gatewayFetch } from '#lib/management/gateway.js';

vi.mock('#lib/management/gateway.js', () => ({ gatewayFetch: vi.fn() }));

const hex32 = (digit = 'a') => digit.repeat(32);

function expectValid<T>(result: Validation<T, never>): T {
  expect(result.ok).toBe(true);
  if (!result.ok) throw new Error(result.formError ?? 'Expected valid result');
  return result.value;
}

describe('agent resource requests', () => {
  it('bounds streamed results before buffering an entire response', async () => {
    const cancel = vi.fn();
    vi.mocked(gatewayFetch).mockResolvedValue(
      new Response(
        new ReadableStream({
          start(controller) {
            controller.enqueue(new Uint8Array(4 * 1024 * 1024 + 1));
          },
          cancel
        })
      )
    );
    const prepared = expectValid(prepareAgentRequest({ action: 'list', apiKey: 'key' }));
    await expect(runAgentRequest(prepared)).rejects.toThrow('too large');
    expect(cancel).toHaveBeenCalledOnce();
  });

  it('preserves native numbers and submission identity', async () => {
    vi.mocked(gatewayFetch).mockResolvedValue(new Response(`{"id":"agent_resource_${hex32()}"}`));
    const prepared = expectValid(
      prepareAgentRequest({
        action: 'create',
        apiKey: 'key',
        route: 'route',
        body: '{"agent_config":{"seed":9007199254740993}}'
      })
    );
    await runAgentRequest(prepared, { submissionKey: 'submission' });
    const [path, options] = vi.mocked(gatewayFetch).mock.calls.at(-1)!;
    expect(path).toBe('/gemini/v1beta/agents');
    expect(options?.body).toContain('9007199254740993');
    expect(options?.headers).toMatchObject({
      Authorization: 'Bearer key',
      'Idempotency-Key': 'submission',
      'X-OLP-Route': 'route'
    });
  });

  it('refuses native provider IDs before dispatch', () => {
    const result = prepareAgentRequest({ action: 'delete', apiKey: 'key', id: 'agents/provider-id' });
    expect(result).toEqual({ ok: false, fieldErrors: {}, formError: 'Enter a gateway agent resource ID.' });
  });

  it('retains the recovery identity without retrying a failed create', async () => {
    vi.mocked(gatewayFetch).mockResolvedValue(
      new Response('unknown acceptance', { status: 409, headers: { 'X-OLP-Resource-ID': 'agent_resource_local' } })
    );
    const before = vi.mocked(gatewayFetch).mock.calls.length;
    const prepared = expectValid(prepareAgentRequest({ action: 'create', apiKey: 'key', route: 'route', body: '{}' }));
    try {
      await runAgentRequest(prepared, { submissionKey: 'same' });
      throw new Error('accepted');
    } catch (error) {
      expect(error).toBeInstanceOf(ResourceRequestError);
      expect((error as ResourceRequestError).resourceId).toBe('agent_resource_local');
    }
    expect(vi.mocked(gatewayFetch).mock.calls.length).toBe(before + 1);
  });
});
