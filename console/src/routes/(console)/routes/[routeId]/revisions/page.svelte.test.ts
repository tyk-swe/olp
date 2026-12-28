import { flushSync } from 'svelte';
import { beforeEach, expect, it, vi } from 'vitest';
import { json, problem, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState } from '#test/mount.js';
import type { RouteDetail, RouteRevision, RouteRevisionDiff } from '#lib/features/routes/revisions/revisionApi.js';

let currentParams = $state<{ routeId?: string }>({});

vi.mock('$app/state', () => ({
  page: {
    get params() {
      return currentParams;
    },
    url: new URL('http://console.test/routes/route-a/revisions')
  }
}));
vi.mock('$app/navigation', () => ({ goto: vi.fn() }));
vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

const { default: RouteRevisionsPage } = await import('./+page.svelte');

function makeRouteDetail(id: string, slug: string): RouteDetail {
  return {
    id,
    slug,
    active_revision_id: `${id}-rev-2`,
    draft_id: `${id}-draft-1`,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-02T00:00:00Z'
  } as unknown as RouteDetail;
}

function makeRevision(routeId: string, slug: string, revision: number): RouteRevision {
  return {
    id: `${routeId}-rev-${revision}`,
    route_id: routeId,
    slug,
    revision,
    source_draft_id: `${routeId}-draft-${revision}`,
    activated_at: '2026-01-02T00:00:00Z',
    activated_by: 'owner@example.test',
    fidelity: 'canonical',
    passthrough: false,
    operations: ['generation'],
    overall_timeout_ms: 30000,
    max_attempts: 2,
    targets: [],
    routing_policy: {}
  } as unknown as RouteRevision;
}

function makeDiff(fromRev: number, toRev: number): RouteRevisionDiff {
  return {
    from_revision: fromRev,
    to_revision: toRev,
    slug_changed: false,
    timeout_changed: true,
    max_attempts_changed: false,
    fidelity_changed: false,
    routing_policy_changed: false,
    behavior_changed: false,
    operations_added: ['embedding'],
    operations_removed: [],
    targets_added: [],
    targets_removed: [],
    targets_changed: []
  } as unknown as RouteRevisionDiff;
}

beforeEach(() => {
  currentParams = {};
});

it('remounts RouteRevisionHistory when routeId changes, clearing selections, diff, and errors', async () => {
  const routeARevisions = [makeRevision('route-a', 'alpha-route', 2), makeRevision('route-a', 'alpha-route', 1)];
  const routeBRevisions = [makeRevision('route-b', 'beta-route', 4), makeRevision('route-b', 'beta-route', 3)];
  let diffCalls = 0;

  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/routes/route-a') return json(makeRouteDetail('route-a', 'alpha-route'));
      if (url.pathname === '/api/v1/routes/route-b') return json(makeRouteDetail('route-b', 'beta-route'));
      if (url.pathname === '/api/v1/routes/route-a/revisions') {
        return json({ items: routeARevisions, next_cursor: null });
      }
      if (url.pathname === '/api/v1/routes/route-b/revisions') {
        return json({ items: routeBRevisions, next_cursor: null });
      }
      if (url.pathname === '/api/v1/routes/route-a/revisions/diff') {
        diffCalls += 1;
        if (diffCalls === 1) return json(makeDiff(1, 2));
        return problem(500, 'Diff service unavailable');
      }
      return json({ title: 'not found' }, 404);
    },
    ['read', 'configure']
  );

  currentParams = { routeId: 'route-a' };
  const { target } = mountWithState(RouteRevisionsPage, {}, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('alpha-route');
    expect(findControl(target, 'From', HTMLSelectElement).value).toBe('route-a-rev-1');
    expect(findControl(target, 'To', HTMLSelectElement).value).toBe('route-a-rev-2');
  });

  // Render a diff, then trigger a diff error so both revisionDiff and diffAction.error are populated.
  clickButton(target, 'Compare');
  await eventually(() => {
    expect(target.querySelector('[aria-label="Revision differences"]')).not.toBeNull();
    expect(target.textContent).toContain('embedding');
  });

  clickButton(target, 'Compare');
  await eventually(() => {
    expect(target.textContent).toContain('Diff service unavailable');
  });

  // Navigate to route-b on the same dynamic route.
  currentParams = { routeId: 'route-b' };
  flushSync();

  await eventually(() => {
    expect(target.textContent).toContain('beta-route');
    expect(findControl(target, 'From', HTMLSelectElement).value).toBe('route-b-rev-3');
    expect(findControl(target, 'To', HTMLSelectElement).value).toBe('route-b-rev-4');
  });

  expect(target.querySelector('[aria-label="Revision differences"]')).toBeNull();
  expect(target.textContent).not.toContain('Diff service unavailable');
});
