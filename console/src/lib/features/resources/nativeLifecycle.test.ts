import { describe, expect, it, vi } from 'vitest';
import type { Validation } from '#lib/editing/validation.js';
import { gatewayFetch } from '#lib/management/gateway.js';
import {
  nativeEndpointCapabilities,
  nativeEndpointKey,
  nativeResourceByteLimit,
  nativeResourceFingerprint,
  nativeResourcePath,
  prepareNativeResourceRequest,
  runNativeResourceRequest,
  type NativeEndpoint,
  type NativeResourceRequest
} from './nativeLifecycle';
import { nativeEndpoint } from './test/fixtures';

vi.mock('#lib/session/client.js', () => ({ apiClient: { GET: vi.fn() } }));
vi.mock('#lib/management/gateway.js', () => ({ gatewayFetch: vi.fn() }));

const local = (kind: string, digit = '1') => `${kind}_${digit.repeat(32)}`;
const endpoint: NativeEndpoint = nativeEndpoint();
const request = (changes: Partial<NativeResourceRequest> = {}): NativeResourceRequest => ({
  endpoint,
  apiKey: 'inference-key',
  route: 'training',
  id: '',
  parents: [],
  body: '{}',
  query: '{}',
  multipart: false,
  files: [],
  ...changes
});

function expectValid<T>(result: Validation<T, never>): T {
  expect(result.ok).toBe(true);
  if (!result.ok) throw new Error(result.formError ?? 'Expected valid result');
  return result.value;
}

describe('native resource lifecycle requests', () => {
  it('binds each nested ID to its declared parent kind', () => {
    const nested: NativeEndpoint = nativeEndpoint({
      operation: 'eval',
      kind: 'eval_output_item',
      action: 'get',
      method: 'GET',
      pattern: '/v1/evals/{parent0}/runs/{parent1}/output_items/{id}',
      ancestors: ['eval', 'eval_run'],
      metered: false
    });
    expect(nativeResourcePath(nested, local('eval_output_item'), [local('eval'), local('eval_run')])).toEqual({
      ok: true,
      value: `/v1/evals/${local('eval')}/runs/${local('eval_run')}/output_items/${local('eval_output_item')}`
    });
    expect(nativeResourcePath(nested, local('eval_output_item'), [local('eval_run'), local('eval')])).toMatchObject({
      ok: false
    });
    expect(nativeResourcePath(nested, 'native-id', [local('eval'), local('eval_run')])).toMatchObject({ ok: false });
    expect(nativeResourcePath({ ...nested, pattern: 'https://foreign.test/x' }, '', [])).toMatchObject({ ok: false });
  });
  it('uses bounded native multipart skill files and string metadata', async () => {
    const skill: NativeEndpoint = nativeEndpoint({
      operation: 'skill',
      surface: 'anthropic',
      kind: 'skill',
      pattern: '/anthropic/v1/skills',
      metered: false
    });
    const upload = request({
      endpoint: skill,
      multipart: true,
      body: '{"display_title":"My skill","beta":"fixture"}',
      files: [new File(['instructions'], 'SKILL.md', { type: 'text/markdown' }), new File(['notes'], 'notes.txt')]
    });
    const reordered = { ...upload, body: '{ "beta": "fixture", "display_title": "My skill" }' };
    const preparedUpload = expectValid(prepareNativeResourceRequest(upload));
    const preparedReordered = expectValid(prepareNativeResourceRequest(reordered));
    const before = await nativeResourceFingerprint(preparedUpload);
    expect(await nativeResourceFingerprint(preparedReordered)).toBe(before);
    vi.mocked(gatewayFetch).mockResolvedValue(new Response('{}'));
    for (const input of [preparedUpload, preparedReordered]) {
      await runNativeResourceRequest(input, { submissionKey: 'submission' });
      const [, options] = vi.mocked(gatewayFetch).mock.calls.at(-1)!;
      expect(options?.headers).not.toHaveProperty('Content-Type');
      const form = options?.body as FormData;
      expect([...form.keys()]).toEqual(['beta', 'display_title', 'files[]', 'files[]']);
      expect(form.get('display_title')).toBe('My skill');
      expect(form.get('beta')).toBe('fixture');
      expect(form.getAll('files[]').map((file) => (file as File).name)).toEqual(['SKILL.md', 'notes.txt']);
    }
    const edited = expectValid(
      prepareNativeResourceRequest({
        ...upload,
        files: [new File(['changed'], 'SKILL.md', { type: 'text/markdown' }), upload.files[1]]
      })
    );
    expect(await nativeResourceFingerprint(edited)).not.toBe(before);
    const within = expectValid(
      prepareNativeResourceRequest({
        ...upload,
        files: [new File([new Uint8Array(nativeResourceByteLimit - 1024)], 'within')]
      })
    );
    await expect(runNativeResourceRequest(within, { submissionKey: 'submission' })).resolves.toBeDefined();
    expect(
      prepareNativeResourceRequest({
        ...upload,
        files: [new File([new Uint8Array(nativeResourceByteLimit + 1)], 'big')]
      })
    ).toMatchObject({ ok: false });
  });
  it('stringifies numeric and boolean query parameter values', () => {
    const prepared = expectValid(prepareNativeResourceRequest(request({ query: '{"limit":10,"active":true}' })));
    expect(prepared.path).toBe('/v1/fine_tuning/jobs?active=true&limit=10');
  });

  it('formats endpoint keys and derives endpoint capabilities', () => {
    const createJob = nativeEndpoint();
    expect(nativeEndpointKey(createJob)).toBe('POST /v1/fine_tuning/jobs');
    expect(nativeEndpointCapabilities(createJob)).toEqual({
      writesBody: true,
      requiresMultipart: false,
      supportsMultipart: false,
      multipart: false,
      requiresRoute: true
    });

    const getJob = nativeEndpoint({ action: 'get', method: 'GET', pattern: '/v1/fine_tuning/jobs/{id}' });
    expect(nativeEndpointCapabilities(getJob)).toEqual({
      writesBody: false,
      requiresMultipart: false,
      supportsMultipart: false,
      multipart: false,
      requiresRoute: false
    });

    const skillCreate = nativeEndpoint({
      operation: 'skill',
      surface: 'anthropic',
      kind: 'skill',
      action: 'create',
      method: 'POST',
      pattern: '/anthropic/v1/skills'
    });
    expect(nativeEndpointCapabilities(skillCreate, false)).toEqual({
      writesBody: true,
      requiresMultipart: true,
      supportsMultipart: true,
      multipart: true,
      requiresRoute: true
    });

    const containerFileCreate = nativeEndpoint({
      operation: 'container_file',
      surface: 'openai',
      kind: 'container_file',
      action: 'create',
      method: 'POST',
      pattern: '/v1/containers/{parent0}/files',
      ancestors: ['container']
    });
    expect(nativeEndpointCapabilities(containerFileCreate, false)).toEqual({
      writesBody: true,
      requiresMultipart: false,
      supportsMultipart: true,
      multipart: false,
      requiresRoute: false
    });
    expect(nativeEndpointCapabilities(containerFileCreate, true)).toEqual({
      writesBody: true,
      requiresMultipart: false,
      supportsMultipart: true,
      multipart: true,
      requiresRoute: false
    });

    expect(nativeEndpointCapabilities(null, true)).toEqual({
      writesBody: false,
      requiresMultipart: false,
      supportsMultipart: false,
      multipart: false,
      requiresRoute: false
    });
  });
});
