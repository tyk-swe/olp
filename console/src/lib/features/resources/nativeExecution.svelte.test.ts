import { webcrypto } from 'node:crypto';
import { describe, expect, it, vi } from 'vitest';
import { gatewayFetch } from '#lib/management/gateway.js';
import { mountState } from '#test/mount.js';
import { useNativeResourceExecutor } from './nativeExecution.svelte';
import { ResourceRequestError } from './lifecycle';
import type { NativeResourceRequest } from './nativeLifecycle';
import { nativeEndpoint } from './test/fixtures';

vi.mock('#lib/management/gateway.js', () => ({ gatewayFetch: vi.fn() }));

const hex32 = (digit: string) => digit.repeat(32);

function stubCrypto() {
  vi.stubGlobal('crypto', {
    randomUUID: () => webcrypto.randomUUID(),
    subtle: {
      digest: (algorithm: AlgorithmIdentifier, data: BufferSource) =>
        webcrypto.subtle.digest(
          algorithm,
          ArrayBuffer.isView(data)
            ? new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
            : new Uint8Array(data as ArrayBuffer)
        )
    }
  });
}

function makeRequest(overrides: Partial<NativeResourceRequest> = {}): NativeResourceRequest {
  return {
    endpoint: nativeEndpoint(),
    apiKey: 'inference-key',
    route: 'training',
    id: '',
    parents: [],
    body: '{}',
    query: '{}',
    multipart: false,
    files: [],
    ...overrides
  };
}

describe('useNativeResourceExecutor', () => {
  it('runs GET requests without an idempotency key and invokes onResponse', async () => {
    vi.mocked(gatewayFetch).mockResolvedValue(new Response('{"status":"ok"}', { status: 200 }));
    const { value: executor } = mountState(() => useNativeResourceExecutor());
    const onResponse = vi.fn();

    const ok = await executor.execute(
      makeRequest({
        endpoint: nativeEndpoint({
          action: 'get',
          method: 'GET',
          pattern: '/v1/fine_tuning/jobs/{id}',
          metered: false
        }),
        id: `fine_tuning_job_${hex32('1')}`
      }),
      { onResponse }
    );

    expect(ok).toBe(true);
    expect(onResponse).toHaveBeenCalledWith({ text: '{"status":"ok"}', resourceId: null });
    const [, init] = vi.mocked(gatewayFetch).mock.calls.at(-1)!;
    expect(init?.headers).not.toHaveProperty('Idempotency-Key');
  });

  it('rotates idempotency keys only after definitive mutation rejection and forwards ResourceRequestError', async () => {
    stubCrypto();
    const submissionKeys: string[] = [];
    const responses = [
      new Response('Unconfirmed', { status: 400 }),
      new Response('Confirmed not accepted', {
        status: 400,
        headers: { 'X-OLP-Mutation-Status': 'not_accepted', 'X-OLP-Resource-ID': `context_cache_${hex32('9')}` }
      }),
      new Response('Retry failed', { status: 503 })
    ];
    vi.mocked(gatewayFetch).mockImplementation((_path, init) => {
      const headers = (init?.headers ?? {}) as Record<string, string>;
      submissionKeys.push(headers['Idempotency-Key']);
      return Promise.resolve(responses[submissionKeys.length - 1]);
    });

    const { value: executor } = mountState(() => useNativeResourceExecutor());
    const errors: ResourceRequestError[] = [];
    const patchRequest = makeRequest({
      endpoint: nativeEndpoint({
        operation: 'context_cache',
        surface: 'gemini',
        kind: 'context_cache',
        action: 'patch',
        method: 'PATCH',
        pattern: '/gemini/v1beta/cachedContents/{id}',
        metered: true
      }),
      route: '',
      id: `context_cache_${hex32('1')}`,
      body: '{"ttl":"3600s"}'
    });

    for (let attempt = 0; attempt < responses.length; attempt += 1) {
      const ok = await executor.execute(patchRequest, { onError: (error) => errors.push(error) });
      expect(ok).toBe(false);
    }

    expect(submissionKeys).toHaveLength(3);
    expect(submissionKeys[0]).toBeTruthy();
    expect(submissionKeys[1]).toBe(submissionKeys[0]);
    expect(submissionKeys[2]).toBeTruthy();
    expect(submissionKeys[2]).not.toBe(submissionKeys[1]);
    expect(errors).toHaveLength(3);
    expect(errors[1].definitiveMutationRejection).toBe(true);
    expect(errors[1].resourceId).toBe(`context_cache_${hex32('9')}`);
  });

  it('skips execution when confirm returns false', async () => {
    vi.mocked(gatewayFetch).mockClear();
    const { value: executor } = mountState(() => useNativeResourceExecutor());
    const onStart = vi.fn();

    const ok = await executor.execute(
      makeRequest({
        endpoint: nativeEndpoint({
          action: 'delete',
          method: 'DELETE',
          pattern: '/v1/fine_tuning/jobs/{id}',
          metered: false
        }),
        id: `fine_tuning_job_${hex32('2')}`
      }),
      { confirm: async () => false, onStart }
    );

    expect(ok).toBe(false);
    expect(onStart).not.toHaveBeenCalled();
    expect(gatewayFetch).not.toHaveBeenCalled();
  });

  it('creates and revokes blob download URLs on content responses, clearDownload, and unmount', async () => {
    const createObjectURL = vi.fn(() => 'blob:native-download');
    const revokeObjectURL = vi.fn();
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL, revokeObjectURL }));
    vi.mocked(gatewayFetch).mockResolvedValue(new Response(new Uint8Array([1, 2, 3, 4]), { status: 200 }));

    const { value: executor, unmount } = mountState(() => useNativeResourceExecutor());
    const id = `container_file_${hex32('3')}`;
    const ok = await executor.execute(
      makeRequest({
        endpoint: nativeEndpoint({
          operation: 'container_file',
          surface: 'openai',
          kind: 'container_file',
          action: 'content',
          method: 'GET',
          pattern: '/v1/containers/{parent0}/files/{id}/content',
          ancestors: ['container'],
          metered: false
        }),
        id,
        parents: [`container_${hex32('4')}`]
      })
    );

    expect(ok).toBe(true);
    expect(executor.download).toEqual({ url: 'blob:native-download', name: `${id}.bin`, bytes: 4 });

    executor.clearDownload();
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:native-download');
    expect(executor.download).toBeNull();

    // Create another download and verify unmount revokes it
    await executor.execute(
      makeRequest({
        endpoint: nativeEndpoint({
          operation: 'container_file',
          surface: 'openai',
          kind: 'container_file',
          action: 'content',
          method: 'GET',
          pattern: '/v1/containers/{parent0}/files/{id}/content',
          ancestors: ['container'],
          metered: false
        }),
        id,
        parents: [`container_${hex32('4')}`]
      })
    );
    expect(executor.download?.url).toBe('blob:native-download');
    unmount();
    expect(revokeObjectURL).toHaveBeenCalledTimes(2);
  });

  it('aborts in-flight requests without surfacing an error message', async () => {
    vi.mocked(gatewayFetch).mockImplementation(
      (_path, init) =>
        new Promise((_resolve, reject) => {
          init?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
        })
    );

    const { value: executor } = mountState(() => useNativeResourceExecutor());
    const pending = executor.execute(
      makeRequest({
        endpoint: nativeEndpoint({
          action: 'get',
          method: 'GET',
          pattern: '/v1/fine_tuning/jobs/{id}',
          metered: false
        }),
        id: `fine_tuning_job_${hex32('5')}`
      })
    );

    expect(executor.busy).toBe(true);
    executor.abort();
    const ok = await pending;
    expect(ok).toBe(false);
    expect(executor.busy).toBe(false);
    expect(executor.error).toBe('');
  });
});
