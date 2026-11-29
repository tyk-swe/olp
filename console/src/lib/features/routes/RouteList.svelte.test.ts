import { expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState } from '#test/mount.js';
import RouteList from './RouteList.svelte';
import { routeList } from './routeListState';

it('keeps previous routes read only while the next page loads', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.searchParams.has('cursor'))
        return new Promise<Response>(() => {});
      if (url.pathname !== '/api/v1/routes') return json({ items: [] });
      return json({
        items: [
          {
            id: 'route',
            slug: 'support',
            etag: 'etag',
            state: 'active',
            revision_count: 1,
            latest_revision: {
              revision: 1,
              operations: ['generation'],
              targets: [],
              activated_at: '2026-01-01T00:00:00Z'
            }
          }
        ],
        next_cursor: 'older'
      });
    },
    ['read', 'configure']
  );
  const listState = $state(routeList.empty());
  const { target } = mountWithState(RouteList, { listState }, { attach: true });
  await eventually(() =>
    expect(findButton(target, 'Retire')?.disabled).toBe(false)
  );

  const next = [...target.querySelectorAll('button')].find(
    (button) => button.textContent?.trim() === 'Next' && !button.disabled
  )!;
  next.click();

  await eventually(() =>
    expect(findButton(target, 'Retire')?.disabled).toBe(true)
  );
});
