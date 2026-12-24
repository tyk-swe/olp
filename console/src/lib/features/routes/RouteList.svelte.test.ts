import { afterEach, expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import RouteList from './RouteList.svelte';
import { routeList } from './routeListState';
import { routePublishHandoff } from './routePublishHandoff.svelte.js';

afterEach(() => {
  routePublishHandoff.clear();
});

function routeItem(overrides: Partial<Record<string, unknown>> = {}) {
  return {
    id: 'route',
    slug: 'support',
    etag: 'etag',
    state: 'active',
    project_id: null,
    project_name: null,
    revision_count: 1,
    latest_revision: { revision: 1, operations: ['generation'], targets: [], activated_at: '2026-01-01T00:00:00Z' },
    ...overrides
  };
}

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

it('filters routes client-side by search, status, and project and links Test and Clone actions', async () => {
  const allItems = [
    routeItem({ id: 'r1', slug: 'gpt-4o-prod', state: 'active', project_id: 'p1', project_name: 'Customer Support' }),
    routeItem({ id: 'r2', slug: 'llama-3-internal', state: 'active', project_id: null, project_name: null }),
    routeItem({ id: 'r3', slug: 'gpt-35-legacy', state: 'retired', project_id: 'p2', project_name: 'Internal Tools' })
  ];
  serve(
    routes({
      'GET /api/v1/route-drafts': { items: [] },
      'GET /api/v1/project-memberships': {
        items: [
          { id: 'p1', name: 'Customer Support', role: 'manager' },
          { id: 'p2', name: 'Internal Tools', role: 'manager' }
        ]
      },
      'GET /api/v1/routes': (request) => {
        const params = new URL(request.url).searchParams;
        if (params.get('cursor') === 'page-2') {
          return { items: allItems.slice(2) };
        }
        return { items: allItems.slice(0, 2), next_cursor: 'page-2' };
      }
    }),
    ['read', 'configure', 'playground']
  );

  const listState = $state(routeList.empty());
  const { target } = mountWithState(RouteList, { listState }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('gpt-4o-prod'));

  // Active routes show Test and Clone links; pagination is present while unfiltered.
  expect(target.querySelector('a[href$="/playground?route=gpt-4o-prod"]')?.textContent?.trim()).toBe(
    'Test in Playground'
  );
  expect(target.querySelector('a[href$="/routes/new?clone=r1"]')?.textContent?.trim()).toBe('Clone');
  expect(findButton(target, 'Next')).toBeDefined();

  // Persistent sr-only status region is mounted before filters change and silent while unfiltered.
  const statusRegion = target.querySelector('p.sr-only[role="status"]');
  expect(statusRegion).not.toBeNull();
  expect(statusRegion?.getAttribute('aria-atomic')).toBe('true');
  expect(statusRegion?.textContent).toBe('');

  // Filter by status = retired loads full list and hides pagination.
  const statusSelect = target.querySelector<HTMLSelectElement>('select[aria-label="Status"]')!;
  setFieldValue(statusSelect, 'retired');
  await eventually(() => expect(target.textContent).toContain('gpt-35-legacy'));
  expect(target.textContent).not.toContain('gpt-4o-prod');
  expect(target.querySelector('a[href$="/playground?route=gpt-35-legacy"]')).toBeNull();
  expect(target.querySelector('a[href$="/routes/new?clone=r3"]')).toBeNull();
  expect(findButton(target, 'Next')).toBeUndefined();
  expect(statusRegion?.textContent).toBe('1 matching route');

  // Filter by search substring.
  setFieldValue(statusSelect, 'all');
  const searchInput = target.querySelector<HTMLInputElement>('input[type="search"]')!;
  setFieldValue(searchInput, 'gpt');
  await eventually(() => expect(statusRegion?.textContent).toBe('2 matching routes'));

  setFieldValue(searchInput, 'llama');
  await eventually(() => expect(target.textContent).toContain('llama-3-internal'));
  expect(target.textContent).not.toContain('gpt-4o-prod');
  expect(target.textContent).not.toContain('gpt-35-legacy');
  await eventually(() => expect(statusRegion?.textContent).toBe('1 matching route'));

  // Zero-match filter announces empty result state.
  setFieldValue(searchInput, 'nonexistent-route');
  await eventually(() => expect(statusRegion?.textContent).toBe('No matching routes'));

  // Filter by project = Customer Support.
  setFieldValue(searchInput, '');
  const projectSelect = target.querySelector<HTMLSelectElement>('select[aria-label="Project"]')!;
  setFieldValue(projectSelect, 'p1');
  await eventually(() => expect(target.textContent).toContain('gpt-4o-prod'));
  expect(target.textContent).not.toContain('llama-3-internal');
  await eventually(() => expect(statusRegion?.textContent).toBe('1 matching route'));

  // Filter by Installation-wide.
  setFieldValue(projectSelect, '__global__');
  await eventually(() => expect(target.textContent).toContain('llama-3-internal'));
  expect(target.textContent).not.toContain('gpt-4o-prod');
  expect(statusRegion?.textContent).toBe('1 matching route');

  // Clearing all filters restores cursor pagination and clears filter status.
  setFieldValue(projectSelect, 'all');
  await eventually(() => expect(findButton(target, 'Next')).toBeDefined());
  expect(statusRegion?.textContent).toBe('');
});
