import { afterEach, expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ApiKeyInventory from './ApiKeyInventory.svelte';
import { apiKeyList } from './apiKeyListState';
import { apiKey } from './test/fixtures';

const pageState = vi.hoisted(() => ({ url: new URL('http://console.test/keys') }));

let reactiveUrl = $state(pageState.url);

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return reactiveUrl;
    }
  }
}));

vi.mock('$app/navigation', () => ({
  goto: vi.fn(async (destination: string) => {
    reactiveUrl = new URL(destination, 'http://console.test');
  })
}));

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

const capabilities = { local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true };

afterEach(() => {
  reactiveUrl = new URL('http://console.test/keys');
});

it('announces settled API key filter counts and empty states while suppressing placeholder fetches', async () => {
  const pausedFetch = Promise.withResolvers<Response>();
  const activeKey1 = apiKey({ id: 'k1', lookup_id: 'l1', name: 'prod-key', etag: 'e1' });
  const activeKey2 = apiKey({ id: 'k2', lookup_id: 'l2', name: 'staging-key', etag: 'e2' });

  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      'GET /api/v1/project-memberships': { items: [] },
      'GET /api/v1/users': { items: [] },
      'GET /api/v1/api-keys': (request) => {
        const status = new URL(request.url).searchParams.get('status');
        if (status === 'paused') return pausedFetch.promise;
        if (status === 'active') return json({ items: [activeKey1] });
        if (status === 'revoked') return json({ items: [] });
        return json({ items: [activeKey1, activeKey2] });
      }
    }),
    ['read', 'keys']
  );

  const listState = $state(apiKeyList.empty());
  const { target } = mountWithState(
    ApiKeyInventory,
    { listState, canManage: true, onSecret: vi.fn() },
    { attach: true }
  );

  // Persistent sr-only status element is mounted before any filter changes and silent on initial load.
  const statusRegion = target.querySelector('p.sr-only[role="status"]');
  expect(statusRegion).not.toBeNull();
  expect(statusRegion?.getAttribute('aria-atomic')).toBe('true');

  await eventually(() => expect(target.textContent).toContain('prod-key'));
  expect(statusRegion?.textContent).toBe('');

  // Switching to a pending filtered query suppresses the count while placeholder data is updating.
  const statusSelect = findControl(target, 'Status', HTMLSelectElement);
  setFieldValue(statusSelect, 'paused');
  await eventually(() => expect(target.querySelector('.updating[role="status"]')?.textContent).toBe('Updating…'));
  expect(statusRegion?.textContent).toBe('');

  // Resolving the filtered query announces the settled count.
  pausedFetch.resolve(json({ items: [activeKey1, activeKey2] }));
  await eventually(() => expect(statusRegion?.textContent).toBe('2 matching API keys'));

  // Singular match announces singular count.
  setFieldValue(statusSelect, 'active');
  await eventually(() => expect(statusRegion?.textContent).toBe('1 matching API key'));

  // Zero-match filter announces empty-filter message.
  setFieldValue(statusSelect, 'revoked');
  await eventually(() => expect(statusRegion?.textContent).toBe('No matching API keys'));
});
