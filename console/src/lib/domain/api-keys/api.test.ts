import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { getApiKey, listApiKeyPage } from './api.js';

const key = { id: 'key-id', name: 'Service' };

describe('API key reads', () => {
  it('loads key details', async () => {
    serve((request) => {
      route(request, 'GET', `/api/v1/api-keys/${key.id}`);
      return json(key);
    });

    expect(await getApiKey(key.id)).toEqual(key);
  });

  it('passes a creator filter when loading a key page', async () => {
    serve((request) => {
      route(request, 'GET', '/api/v1/api-keys');
      const query = new URL(request.url).searchParams;
      expect(query.get('created_by')).toBe('owner');
      expect(query.get('cursor')).toBe('next');
      return json({ items: [key] });
    });

    expect((await listApiKeyPage('next', undefined, 'owner')).items).toEqual([key]);
  });
});
