import { expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { listApiKeyPage } from './api.js';

it('passes a creator filter when loading a key page', async () => {
  const key = { id: 'key-id', name: 'Service' };
  serve(
    routes({
      'GET /api/v1/api-keys': (request) => {
        const query = new URL(request.url).searchParams;
        expect(query.get('created_by')).toBe('owner');
        expect(query.get('cursor')).toBe('next');
        return { items: [key] };
      }
    })
  );

  expect((await listApiKeyPage('next', undefined, 'owner')).items).toEqual([key]);
});
