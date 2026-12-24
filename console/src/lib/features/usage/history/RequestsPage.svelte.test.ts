import { expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { mountWithState } from '#test/mount.js';
import RequestsPage from './RequestsPage.svelte';
import { requestUrl } from './requestListState.js';

vi.mock('$app/navigation', () => ({ goto: vi.fn() }));

it('sets document.title to Requests on the list view and Request <requestId> on detail views', async () => {
  serve(
    routes({
      'GET /api/v1/auth/capabilities': () => json({ limits_enforced: true }),
      'GET /api/v1/requests': () => json({ items: [], next_cursor: null }),
      'GET /api/v1/requests/req-42': () => json({ id: 'req-42', attempts: [] })
    }),
    ['read', 'usage']
  );

  const listState = $state(requestUrl.state(new URLSearchParams()));
  const listView = mountWithState(RequestsPage, { listState });
  expect(document.title.startsWith('Requests · ')).toBe(true);
  await listView.unmount();

  const detailState = $state(requestUrl.state(new URLSearchParams()));
  mountWithState(RequestsPage, { requestId: 'req-42', listState: detailState });
  expect(document.title.startsWith('Request req-42 · ')).toBe(true);
});
