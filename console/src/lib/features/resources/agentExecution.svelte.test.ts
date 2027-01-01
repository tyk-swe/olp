import { describe, expect, it, vi } from 'vitest';
import { gatewayFetch } from '#lib/management/gateway.js';
import { mountState } from '#test/mount.js';
import { defaultAgentDefinition, useAgentResourceExecutor } from './agentExecution.svelte';
import { ResourceRequestError } from './lifecycle';

vi.mock('#lib/management/gateway.js', () => ({ gatewayFetch: vi.fn() }));

const hex32 = (digit: string) => digit.repeat(32);

describe('useAgentResourceExecutor', () => {
  it('reuses create idempotency keys for retries of the same payload and rotates on payload change or reset', async () => {
    const submissionKeys: string[] = [];
    const agentId = `agent_resource_${hex32('1')}`;
    const responses = [
      new Response('Temporary upstream failure', { status: 503 }),
      new Response(JSON.stringify({ id: agentId }), { status: 200 }),
      new Response(JSON.stringify({ id: `agent_resource_${hex32('2')}` }), { status: 200 })
    ];
    vi.mocked(gatewayFetch).mockImplementation((_path, init) => {
      const headers = (init?.headers ?? {}) as Record<string, string>;
      submissionKeys.push(headers['Idempotency-Key']);
      return Promise.resolve(responses[submissionKeys.length - 1]);
    });

    const { value: executor } = mountState(() => useAgentResourceExecutor());
    const onStart = vi.fn();
    const onResponse = vi.fn();

    const first = await executor.execute(
      { action: 'create', apiKey: 'inference-key', route: 'gemini-agents', body: defaultAgentDefinition },
      { onStart, onResponse }
    );
    expect(first).toBe(false);
    expect(onStart).toHaveBeenCalledTimes(1);
    expect(onResponse).not.toHaveBeenCalled();

    const retry = await executor.execute(
      { action: 'create', apiKey: 'inference-key', route: 'gemini-agents', body: defaultAgentDefinition },
      { onStart, onResponse }
    );
    expect(retry).toBe(true);
    expect(onResponse).toHaveBeenCalledWith({
      text: JSON.stringify({ id: agentId }),
      id: agentId,
      nextPageToken: null
    });

    executor.reset();
    const next = await executor.execute({
      action: 'create',
      apiKey: 'inference-key',
      route: 'gemini-agents',
      body: defaultAgentDefinition
    });
    expect(next).toBe(true);

    expect(submissionKeys).toHaveLength(3);
    expect(submissionKeys[0]).toBeTruthy();
    expect(submissionKeys[1]).toBe(submissionKeys[0]);
    expect(submissionKeys[2]).toBeTruthy();
    expect(submissionKeys[2]).not.toBe(submissionKeys[1]);
  });

  it('invokes onInvalidField and sets definition field error on malformed JSON without calling the gateway', async () => {
    vi.mocked(gatewayFetch).mockClear();
    const { value: executor } = mountState(() => useAgentResourceExecutor());
    const onInvalidField = vi.fn();
    const onStart = vi.fn();

    const ok = await executor.execute(
      { action: 'create', apiKey: 'inference-key', route: 'gemini-agents', body: '{broken' },
      { onInvalidField, onStart }
    );

    expect(ok).toBe(false);
    expect(onInvalidField).toHaveBeenCalledTimes(1);
    expect(onStart).not.toHaveBeenCalled();
    expect(executor.fieldErrors.definition).toBeTruthy();
    expect(gatewayFetch).not.toHaveBeenCalled();
  });

  it('tracks list and list-next busy keys without sending an idempotency key', async () => {
    const observedKeys: string[] = [];
    let release!: () => void;
    vi.mocked(gatewayFetch).mockImplementation(
      () =>
        new Promise((resolve) => {
          release = () =>
            resolve(new Response(JSON.stringify({ items: [], next_page_token: 'page-2' }), { status: 200 }));
        })
    );

    const { value: executor } = mountState(() => useAgentResourceExecutor());
    const onResponse = vi.fn();

    const firstPending = executor.execute({ action: 'list', apiKey: 'inference-key' }, { onResponse });
    observedKeys.push(executor.key);
    release();
    expect(await firstPending).toBe(true);

    const nextPending = executor.execute(
      { action: 'list', apiKey: 'inference-key', pageToken: 'page-2' },
      { onResponse }
    );
    observedKeys.push(executor.key);
    release();
    expect(await nextPending).toBe(true);

    expect(observedKeys).toEqual(['list', 'list-next']);
    const [path, init] = vi.mocked(gatewayFetch).mock.calls.at(-1)!;
    expect(path).toBe('/gemini/v1beta/agents?page_token=page-2');
    expect(init?.headers).not.toHaveProperty('Idempotency-Key');
    expect(onResponse).toHaveBeenLastCalledWith({
      text: JSON.stringify({ items: [], next_page_token: 'page-2' }),
      id: null,
      nextPageToken: 'page-2'
    });
  });

  it('forwards ResourceRequestError with resourceId to onError and records the error message', async () => {
    const resourceId = `agent_resource_${hex32('9')}`;
    vi.mocked(gatewayFetch).mockResolvedValue(
      new Response('Upstream rejected request', { status: 400, headers: { 'X-OLP-Resource-ID': resourceId } })
    );

    const { value: executor } = mountState(() => useAgentResourceExecutor());
    const errors: ResourceRequestError[] = [];

    const ok = await executor.execute(
      { action: 'get', apiKey: 'inference-key', id: `agent_resource_${hex32('1')}` },
      { onError: (error) => errors.push(error) }
    );

    expect(ok).toBe(false);
    expect(errors).toHaveLength(1);
    expect(errors[0]).toBeInstanceOf(ResourceRequestError);
    expect(errors[0].resourceId).toBe(resourceId);
    expect(executor.error).toContain('Resource request failed (HTTP 400).');
  });

  it('aborts in-flight requests on abort() and unmount without surfacing an error message', async () => {
    const signals: AbortSignal[] = [];
    vi.mocked(gatewayFetch).mockImplementation(
      (_path, init) =>
        new Promise((_resolve, reject) => {
          if (init?.signal) signals.push(init.signal);
          init?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
        })
    );

    const { value: executor, unmount } = mountState(() => useAgentResourceExecutor());
    const firstPending = executor.execute({ action: 'list', apiKey: 'inference-key' });

    expect(executor.busy).toBe(true);
    executor.abort();
    expect(await firstPending).toBe(false);
    expect(executor.busy).toBe(false);
    expect(executor.error).toBe('');
    expect(signals[0]?.aborted).toBe(true);

    const secondPending = executor.execute({ action: 'list', apiKey: 'inference-key' });
    expect(executor.busy).toBe(true);
    unmount();
    expect(await secondPending).toBe(false);
    expect(signals[1]?.aborted).toBe(true);
    expect(executor.error).toBe('');
  });
});
