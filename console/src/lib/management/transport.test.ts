import { describe, expect, it } from 'vitest';
import { createManagementClient, requestNative } from './transport';

const passthroughAuth = {
  onRequest({ request }: { request: Request }) {
    return request;
  }
};

describe('requestNative', () => {
  it('parses native JSON responses and rejects invalid JSON payloads', async () => {
    const validClient = createManagementClient({
      origin: 'http://console.test',
      fetch: async () =>
        new Response('{"items":[],"total":1}', { status: 200, headers: { 'content-type': 'application/json' } }),
      authentication: passthroughAuth
    });
    const data = await requestNative(validClient, 'get', '/api/v1/providers', {}, []);
    expect(data).toEqual({ items: [], total: 1 });

    const brokenClient = createManagementClient({
      origin: 'http://console.test',
      fetch: async () => new Response('{not-json', { status: 200, headers: { 'content-type': 'application/json' } }),
      authentication: passthroughAuth
    });
    await expect(requestNative(brokenClient, 'get', '/api/v1/providers', {}, [])).rejects.toMatchObject({
      problem: { status: 502, title: 'The API response is not valid JSON' }
    });
  });
});
