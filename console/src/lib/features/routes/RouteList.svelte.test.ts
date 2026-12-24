import { afterEach, expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import RouteList from './RouteList.svelte';
import { routeList } from './routeListState';
import { routePublishHandoff } from './routePublishHandoff.svelte.js';

afterEach(() => {
  routePublishHandoff.clear();
});

it('keeps previous routes read only while the next page loads', async () => {
  serve(
    routes({
      'GET /api/v1/route-drafts': {
        items: [{ id: 'source', slug: 'published', state: 'validated', based_on_revision_id: 'revision' }]
      },
      'GET /api/v1/routes': (request) =>
        new URL(request.url).searchParams.has('cursor')
          ? new Promise<Response>(() => {})
          : {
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
            }
    }),
    ['read', 'configure']
  );
  const listState = $state(routeList.empty());
  const { target } = mountWithState(RouteList, { listState }, { attach: true });
  await eventually(() => expect(findButton(target, 'Retire')?.disabled).toBe(false));

  expect(target.querySelector('a[href$="/routes/route"]')?.textContent?.trim()).toBe('Edit');
  expect(target.querySelector('a[href$="/routes/route/revisions"]')?.textContent?.trim()).toBe('History');
  expect(target.querySelector('a[href$="/routes/new"]')?.textContent?.trim()).toBe('New route');
  expect(target.querySelectorAll('table')).toHaveLength(1);

  const next = [...target.querySelectorAll('button')].find(
    (button) => button.textContent?.trim() === 'Next' && !button.disabled
  )!;
  next.click();

  await eventually(() => expect(findButton(target, 'Retire')?.disabled).toBe(true));
});

it('links open drafts directly to the draft editor', async () => {
  serve(
    routes({
      'GET /api/v1/route-drafts': (request) =>
        new URL(request.url).searchParams.has('cursor')
          ? {
              items: [
                {
                  id: 'draft',
                  slug: 'pending',
                  state: 'draft',
                  based_on_revision_id: 'restored',
                  updated_at: '2026-01-01T00:00:00Z'
                }
              ]
            }
          : {
              items: [{ id: 'source', slug: 'published', state: 'validated', based_on_revision_id: 'revision' }],
              next_cursor: 'older'
            }
    }),
    ['read', 'configure']
  );
  const listState = $state(routeList.empty());
  const { target } = mountWithState(RouteList, { listState });
  await eventually(() => expect(target.textContent).toContain('pending'));
  expect(target.textContent).toContain('Unpublished drafts');
  expect(target.querySelector('a[href$="/routes/draft?draft=1"]')?.textContent?.trim()).toBe('Edit draft');
});

it('shows Test in Playground on active rows only with playground permission', async () => {
  const activeRoute = {
    items: [
      {
        id: 'route',
        slug: 'support',
        etag: 'etag',
        state: 'active',
        revision_count: 1,
        latest_revision: { revision: 1, operations: ['generation'], targets: [], activated_at: '2026-01-01T00:00:00Z' }
      }
    ]
  };
  serve(routes({ 'GET /api/v1/routes': activeRoute }), ['read', 'playground']);
  const withPermissionState = $state(routeList.empty());
  const withPermission = mountWithState(RouteList, { listState: withPermissionState });
  await eventually(() =>
    expect(withPermission.target.querySelector('a[href$="/playground?route=support"]')?.textContent?.trim()).toBe(
      'Test in Playground'
    )
  );

  serve(routes({ 'GET /api/v1/routes': activeRoute }), ['read']);
  const withoutPermissionState = $state(routeList.empty());
  const withoutPermission = mountWithState(RouteList, { listState: withoutPermissionState });
  await eventually(() => expect(withoutPermission.target.textContent).toContain('support'));
  expect(withoutPermission.target.querySelector('a[href*="/playground"]')).toBeNull();
});

it.each([
  { usableKey: false, label: 'Create an API key', href: '/keys/new' },
  { usableKey: true, label: 'Test in Playground', href: '/playground?route=chat-route' }
])(
  'renders a post-publish handoff banner to $label when usable_api_key is $usableKey',
  async ({ usableKey, label, href }) => {
    routePublishHandoff.set({ slug: 'chat-route', revision: 2 });
    serve(
      routes({
        'GET /api/v1/routes': { items: [] },
        'GET /api/v1/overview': { active_providers: 1, enabled_models: 1, active_routes: 1, usable_api_key: usableKey }
      }),
      ['read', 'configure', 'keys', 'playground']
    );

    const listState = $state(routeList.empty());
    const { target } = mountWithState(RouteList, { listState }, { attach: true });
    await eventually(() => {
      const link = target.querySelector<HTMLAnchorElement>('.publish-handoff a.button-primary');
      expect(link?.textContent?.trim()).toBe(label);
      expect(link?.getAttribute('href')).toMatch(new RegExp(`${href.replace(/[?]/g, '\\?')}$`));
    });

    clickButton(target, 'Dismiss');
    await eventually(() => expect(target.querySelector('.publish-handoff')).toBeNull());
  }
);
