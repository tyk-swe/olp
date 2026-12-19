import { afterEach, describe, expect, it, vi } from 'vitest';
import { gatewayFetch } from '#lib/management/gateway.js';
import { nativeOperationRequest, runNativeOperation, type NativeOperation } from './nativeOperation';

vi.mock('#lib/management/gateway.js', () => ({ gatewayFetch: vi.fn() }));

afterEach(() => vi.clearAllMocks());

type RunInput = { operation?: NativeOperation; dialect?: string; route?: string; key?: string; source?: string };

function runNative({
  operation = 'completions',
  dialect = 'openai-completions',
  route = 'chosen-route',
  key = 'olp_test',
  source = '{}'
}: RunInput = {}) {
  return runNativeOperation(operation, dialect, route, key, source);
}

describe('nativeOperationRequest', () => {
  it.each([
    { source: '{bad json}', dialect: 'openai-completions', reason: 'Expected' },
    { source: '[]', dialect: 'openai-completions', reason: 'JSON object' }
  ])('returns an error outcome for invalid input ($reason)', (input) => {
    const outcome = nativeOperationRequest(input.source, 'chosen-route', input.dialect);
    expect(outcome.ok).toBe(false);
    if (!outcome.ok) expect(outcome.error).toContain(input.reason);
  });
});

it.each([
  { name: 'an unregistered dialect', dialect: 'tei-embeddings' },
  { name: 'an invalid route', route: '../other' },
  { name: 'a blank key', key: '   ' },
  { name: 'a non-object request', source: '[]' },
  { name: 'a streaming request', source: '{"stream":true}' },
  { name: 'an oversized request', source: JSON.stringify({ prompt: 'a'.repeat((16 << 20) + 1) }) }
])('refuses $name before dispatch', async (input) => {
  await expect(runNative(input)).rejects.toThrow();
  expect(gatewayFetch).not.toHaveBeenCalled();
});

it('preserves a valid native result larger than four MiB', async () => {
  const text = 'x'.repeat(5 * 1024 * 1024);
  const raw = JSON.stringify({ text });
  vi.mocked(gatewayFetch).mockResolvedValue(new Response(raw));

  const result = await runNative({ operation: 'ocr', dialect: 'mistral-ocr' });

  expect(result.response).toEqual({ text });
  expect(result.raw).toBe(raw);
});

it.each([
  { response: 'denied', status: 403, error: /not admitted \(403\)/ },
  { response: 'not json', status: 200, error: /invalid native JSON result/ }
])('reports unsuccessful or invalid native responses', async (input) => {
  vi.mocked(gatewayFetch).mockResolvedValue(new Response(input.response, { status: input.status }));
  await expect(runNative()).rejects.toThrow(input.error);
  expect(gatewayFetch).toHaveBeenCalledOnce();
});

it('enforces the published route length for native requests', async () => {
  const tooLong = 'a'.repeat(257);
  const maxValid = 'a'.repeat(256);
  await expect(
    runNative({
      operation: 'ocr',
      dialect: 'azure-document-intelligence-ocr',
      route: tooLong,
      source: '{"model":"","base64Source":"QUJD"}'
    })
  ).rejects.toThrow('Choose an active published route slug.');
  expect(gatewayFetch).not.toHaveBeenCalled();

  vi.mocked(gatewayFetch).mockResolvedValueOnce(new Response('{}'));
  const native = await runNative({
    operation: 'ocr',
    dialect: 'azure-document-intelligence-ocr',
    route: maxValid,
    source: '{"model":"","base64Source":"QUJD"}'
  });
  expect(native.request).toMatchObject({ model: maxValid });
  expect(gatewayFetch).toHaveBeenCalledOnce();
});

it.each(['perplexity-search', 'tavily-search', 'exa-search', 'parallel-search', 'brave-search'])(
  'strips a body model before dispatch for %s',
  async (dialect) => {
    vi.mocked(gatewayFetch).mockResolvedValueOnce(new Response('{}'));
    const result = await runNative({
      operation: 'search',
      dialect,
      route: 'search-route',
      source: '{"model":"search-route","query":"q"}'
    });
    expect(result.request).toEqual({ query: 'q' });
    const [, options] = vi.mocked(gatewayFetch).mock.calls[0] ?? [];
    expect(JSON.parse(String(options?.body))).toEqual({ query: 'q' });
  }
);

it('binds the route model and posts azure ocr to its native path', async () => {
  vi.mocked(gatewayFetch).mockResolvedValue(
    new Response('{"status":"succeeded"}', { status: 200, headers: { 'Content-Type': 'application/json' } })
  );
  const result = await runNative({
    operation: 'ocr',
    dialect: 'azure-document-intelligence-ocr',
    route: 'ocr-route',
    source: '{"model":"","base64Source":"QUJD"}'
  });
  expect(result.request).toMatchObject({ model: 'ocr-route' });
  expect(vi.mocked(gatewayFetch).mock.calls[0]?.[0]).toBe('/native/azure-document-intelligence-ocr/models/ocr-route');
});

it('sends Vertex document processing to its native route path', async () => {
  vi.mocked(gatewayFetch).mockResolvedValue(new Response('{"document":{"text":"x","pages":[]}}', { status: 200 }));
  await runNative({
    operation: 'ocr',
    dialect: 'vertex-document-processing-ocr',
    route: 'ocr-route',
    source: '{"rawDocument":{"content":"QUJD","mimeType":"image/png"}}'
  });
  expect(gatewayFetch).toHaveBeenCalledWith(
    '/native/vertex-document-processing-ocr/models/ocr-route',
    expect.objectContaining({ method: 'POST' })
  );
});
