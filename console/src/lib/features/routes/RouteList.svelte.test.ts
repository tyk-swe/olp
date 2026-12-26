import { afterEach, expect, it, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import RouteList from './RouteList.svelte';
import { routeList } from './routeListState';
import { routePublishHandoff } from './routePublishHandoff.svelte.js';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

afterEach(() => {
  routePublishHandoff.clear();
  vi.mocked(confirmAction).mockReset();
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

it('filters routes server-side by q, status, and project_id with cursor pagination and links Test and Clone actions', async () => {
  const allItems = [
    routeItem({ id: 'r1', slug: 'gpt-4o-prod', state: 'active', project_id: 'p1', project_name: 'Customer Support' }),
    routeItem({ id: 'r2', slug: 'llama-3-internal', state: 'active', project_id: null, project_name: null }),
    routeItem({ id: 'r3', slug: 'gpt-35-legacy', state: 'retired', project_id: 'p2', project_name: 'Internal Tools' }),
    routeItem({ id: 'r4', slug: 'gpt-35-archive', state: 'retired', project_id: 'p2', project_name: 'Internal Tools' })
  ];
  const seenRequests: URL[] = [];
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
        const url = new URL(request.url);
        seenRequests.push(url);
        const params = url.searchParams;
        const q = params.get('q')?.toLowerCase() ?? '';
        const status = params.get('status') ?? '';
        const projectId = params.get('project_id') ?? '';
        const matches = allItems.filter((item) => {
          if (q && !String(item.slug).toLowerCase().includes(q)) return false;
          if (status && item.state !== status) return false;
          if (projectId === 'installation' && item.project_id !== null) return false;
          if (projectId && projectId !== 'installation' && item.project_id !== projectId) return false;
          return true;
        });
        if (params.get('cursor') === 'page-2') {
          return { items: matches.slice(1) };
        }
        return { items: matches.slice(0, 1), next_cursor: matches.length > 1 ? 'page-2' : undefined };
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

  // Filter by status = retired keeps pagination.
  const statusSelect = target.querySelector<HTMLSelectElement>('select[aria-label="Status"]')!;
  setFieldValue(statusSelect, 'retired');
  await eventually(() => expect(target.textContent).toContain('gpt-35-legacy'));
  expect(target.textContent).not.toContain('gpt-4o-prod');
  expect(target.querySelector('a[href$="/playground?route=gpt-35-legacy"]')).toBeNull();
  expect(target.querySelector('a[href$="/routes/new?clone=r3"]')).toBeNull();
  expect(findButton(target, 'Next')).toBeDefined();

  // Paginating filtered results fetches page 2 with status=retired preserved.
  clickButton(target, 'Next');
  await eventually(() => expect(target.textContent).toContain('gpt-35-archive'));
  expect(
    seenRequests.some(
      (url) => url.searchParams.get('status') === 'retired' && url.searchParams.get('cursor') === 'page-2'
    )
  ).toBe(true);

  // Filter by search substring sends q=llama.
  setFieldValue(statusSelect, 'all');
  const searchInput = target.querySelector<HTMLInputElement>('input[type="search"]')!;
  setFieldValue(searchInput, 'gpt');
  await eventually(() => expect(statusRegion?.textContent).toBe('1 matching route on this page'));

  setFieldValue(searchInput, 'llama');
  await eventually(() => expect(target.textContent).toContain('llama-3-internal'));
  expect(seenRequests.some((url) => url.searchParams.get('q') === 'llama')).toBe(true);
  expect(target.textContent).not.toContain('gpt-4o-prod');
  expect(target.textContent).not.toContain('gpt-35-legacy');
  await eventually(() => expect(statusRegion?.textContent).toBe('1 matching route'));

  // Zero-match filter announces empty result state.
  setFieldValue(searchInput, 'nonexistent-route');
  await eventually(() => expect(statusRegion?.textContent).toBe('No matching routes'));

  // Filter by project = Customer Support sends project_id=p1.
  setFieldValue(searchInput, '');
  const projectSelect = target.querySelector<HTMLSelectElement>('select[aria-label="Project"]')!;
  setFieldValue(projectSelect, 'p1');
  await eventually(() => {
    expect(seenRequests.some((url) => url.searchParams.get('project_id') === 'p1')).toBe(true);
    expect(target.textContent).toContain('gpt-4o-prod');
  });
  expect(target.textContent).not.toContain('llama-3-internal');
  await eventually(() => expect(statusRegion?.textContent).toBe('1 matching route'));

  // Filter by Installation-wide sends project_id=installation.
  setFieldValue(projectSelect, '__global__');
  await eventually(() => expect(target.textContent).toContain('llama-3-internal'));
  expect(seenRequests.some((url) => url.searchParams.get('project_id') === 'installation')).toBe(true);
  expect(target.textContent).not.toContain('gpt-4o-prod');
  expect(statusRegion?.textContent).toBe('1 matching route');

  // Never runs collectAll (limit=200).
  expect(seenRequests.every((url) => url.searchParams.get('limit') !== '200')).toBe(true);
  // Clearing all filters restores cursor pagination and clears filter status.
  setFieldValue(projectSelect, 'all');
  await eventually(() => expect(findButton(target, 'Next')).toBeDefined());
  expect(statusRegion?.textContent).toBe('');
});

it('shows a permission-gated Import LiteLLM config action in the empty state', async () => {
  serve(routes({ 'GET /api/v1/routes': { items: [] }, 'GET /api/v1/route-drafts': { items: [] } }), [
    'read',
    'configure'
  ]);
  const permittedState = $state(routeList.empty());
  const permitted = mountWithState(RouteList, { listState: permittedState });
  await eventually(() =>
    expect(
      permitted.target.querySelector('a[href$="/settings/configuration?format=litellm"]')?.textContent?.trim()
    ).toBe('Import LiteLLM config')
  );
  expect(permitted.target.querySelector('a[href$="/settings/configuration?format=portkey"]')?.textContent?.trim()).toBe(
    'Import Portkey config'
  );

  serve(routes({ 'GET /api/v1/routes': { items: [] }, 'GET /api/v1/route-drafts': { items: [] } }), ['read']);
  const viewerState = $state(routeList.empty());
  const viewer = mountWithState(RouteList, { listState: viewerState });
  await eventually(() => expect(viewer.target.textContent).toContain('No published routes'));
  expect(viewer.target.querySelector('a[href*="format=litellm"]')).toBeNull();
  expect(viewer.target.querySelector('a[href*="format=portkey"]')).toBeNull();
});

it('consolidates secondary actions into the row overflow menu and stacks Activated with creator email', async () => {
  serve(
    routes({
      'GET /api/v1/route-drafts': { items: [] },
      'GET /api/v1/routes': {
        items: [
          routeItem({
            id: 'r-active',
            slug: 'chat/gpt-4o-production',
            state: 'active',
            created_by_email: 'alex.rivera@acme-ai.example.com'
          }),
          routeItem({
            id: 'r-retired',
            slug: 'embeddings/text-embedding-3-large',
            state: 'retired',
            created_by_email: null
          })
        ]
      }
    }),
    ['read', 'configure', 'playground']
  );

  const listState = $state(routeList.empty());
  const { target } = mountWithState(RouteList, { listState }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('chat/gpt-4o-production'));

  const headers = [...target.querySelectorAll('thead th')].map((th) => th.textContent?.trim());
  expect(headers).toEqual([
    'Public slug',
    'Status',
    'Latest revision',
    'Operations',
    'Targets',
    'Activated',
    'Actions'
  ]);

  const rows = [...target.querySelectorAll('tbody tr')];
  expect(rows).toHaveLength(2);

  // Active row: Edit inline, secondary actions in overflow menu, stacked Activated + creator email.
  const activeRow = rows[0]!;
  expect(activeRow.querySelectorAll('td')[0]?.classList.contains('route-slug-col')).toBe(true);
  expect(activeRow.querySelectorAll('td')[5]?.querySelector('small')?.textContent?.trim()).toBe(
    'alex.rivera@acme-ai.example.com'
  );
  const activeInlineLinks = [...activeRow.querySelectorAll('.row-actions > a')].map((a) => a.textContent?.trim());
  expect(activeInlineLinks).toEqual(['Edit']);
  const activeTrigger = activeRow.querySelector<HTMLButtonElement>(
    'button[aria-label="Actions for chat/gpt-4o-production"]'
  );
  expect(activeTrigger).not.toBeNull();
  const activeMenu = activeRow.querySelector<HTMLDivElement>(
    '[role="group"][aria-label="Actions for chat/gpt-4o-production"]'
  )!;
  expect([...activeMenu.querySelectorAll('a, button')].map((el) => el.textContent?.trim())).toEqual([
    'Test in Playground',
    'Clone',
    'History',
    'Retire'
  ]);
  expect(activeMenu.querySelector('hr')).not.toBeNull();
  expect(activeMenu.querySelector('button.danger')?.textContent?.trim()).toBe('Retire');

  // Retired row: History inline, no overflow menu trigger, fallback creator label.
  const retiredRow = rows[1]!;
  expect(retiredRow.querySelectorAll('td')[5]?.querySelector('small')?.textContent?.trim()).toBe('A removed account');
  expect([...retiredRow.querySelectorAll('.row-actions > a')].map((a) => a.textContent?.trim())).toEqual(['History']);
  expect(retiredRow.querySelector('[popovertarget]')).toBeNull();
});

it('shows Test in Playground inline with History in menu for playground-only users, and History inline with no menu for read-only users', async () => {
  const activePayload = {
    items: [routeItem({ id: 'r1', slug: 'reasoning/claude-3-7-sonnet-enterprise', state: 'active' })]
  };

  // Playground-only user
  serve(routes({ 'GET /api/v1/route-drafts': { items: [] }, 'GET /api/v1/routes': activePayload }), [
    'read',
    'playground'
  ]);
  const playgroundState = $state(routeList.empty());
  const playgroundMount = mountWithState(RouteList, { listState: playgroundState }, { attach: true });
  await eventually(() =>
    expect(playgroundMount.target.textContent).toContain('reasoning/claude-3-7-sonnet-enterprise')
  );
  const pgRow = playgroundMount.target.querySelector('tbody tr')!;
  expect([...pgRow.querySelectorAll('.row-actions > a')].map((a) => a.textContent?.trim())).toEqual([
    'Test in Playground'
  ]);
  const pgMenu = pgRow.querySelector<HTMLDivElement>(
    '[role="group"][aria-label="Actions for reasoning/claude-3-7-sonnet-enterprise"]'
  )!;
  expect([...pgMenu.querySelectorAll('a, button')].map((el) => el.textContent?.trim())).toEqual(['History']);

  // Read-only user
  serve(routes({ 'GET /api/v1/route-drafts': { items: [] }, 'GET /api/v1/routes': activePayload }), ['read']);
  const readOnlyState = $state(routeList.empty());
  const readOnlyMount = mountWithState(RouteList, { listState: readOnlyState }, { attach: true });
  await eventually(() => expect(readOnlyMount.target.textContent).toContain('reasoning/claude-3-7-sonnet-enterprise'));
  const roRow = readOnlyMount.target.querySelector('tbody tr')!;
  expect([...roRow.querySelectorAll('.row-actions > a')].map((a) => a.textContent?.trim())).toEqual(['History']);
  expect(roRow.querySelector('[popovertarget]')).toBeNull();
});

it('confirms Retire from the overflow menu and disables concurrent retire triggers while pending', async () => {
  let resolveRetire!: () => void;
  let retireCalls = 0;
  serve(
    routes({
      'GET /api/v1/route-drafts': { items: [] },
      'GET /api/v1/routes': {
        items: [
          routeItem({ id: 'r1', slug: 'chat/gpt-4o-production', state: 'active' }),
          routeItem({ id: 'r2', slug: 'reasoning/claude-3-7-sonnet-enterprise', state: 'active' })
        ]
      },
      'POST /api/v1/routes/r1/retire': () => {
        retireCalls += 1;
        return new Promise<Response>((resolve) => {
          resolveRetire = () =>
            resolve(
              new Response(JSON.stringify({ id: 'r1', state: 'retired' }), {
                status: 200,
                headers: { 'content-type': 'application/json' }
              })
            );
        });
      }
    }),
    ['read', 'configure']
  );

  vi.mocked(confirmAction).mockResolvedValueOnce(true);

  const listState = $state(routeList.empty());
  const { target } = mountWithState(RouteList, { listState }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('chat/gpt-4o-production'));

  const retireButtons = [...target.querySelectorAll<HTMLButtonElement>('button.danger')];
  expect(retireButtons).toHaveLength(2);
  retireButtons[0]!.click();

  await eventually(() => {
    expect(confirmAction).toHaveBeenCalledWith(
      expect.objectContaining({ title: 'Retire chat/gpt-4o-production?', confirmLabel: 'Retire route', danger: true })
    );
    expect(retireCalls).toBe(1);
    expect(retireButtons[0]!.textContent?.trim()).toBe('Retiring…');
    expect(retireButtons[0]!.disabled).toBe(true);
    expect(retireButtons[1]!.disabled).toBe(true);
  });

  // Attempting to trigger another retire while pending does not fire a duplicate request.
  retireButtons[1]!.click();
  expect(retireCalls).toBe(1);

  resolveRetire();
  await eventually(() => {
    expect(retireButtons[0]!.textContent?.trim()).toBe('Retire');
    expect(retireButtons[0]!.disabled).toBe(false);
    expect(retireButtons[1]!.disabled).toBe(false);
  });
});
