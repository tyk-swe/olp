import { createQuery } from '@tanstack/svelte-query';
import { getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { listRequests } from '#lib/domain/requests/api.js';
import { json, serve } from '#lib/session/test/transport.js';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { mountState } from '#test/mount.js';
import RequestResultsList from './RequestResultsList.svelte';
import { requestUrl } from './requestListState.js';

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));
vi.mock('$app/state', () => ({ page: { url: new URL('http://console.test/requests?status_code=200') } }));

const sampleRequests = [
  {
    id: 'req-1',
    route: 'support-chat',
    operation: 'generation',
    surface: 'openai-chat',
    status_code: 200,
    error_class: '',
    attempt_count: 1,
    first_byte_ms: 120,
    total_latency_ms: 480,
    input_tokens: 120,
    output_tokens: 45,
    cached_input_tokens: 0,
    cache_write_input_tokens: 0,
    estimated_cost: '0.0012',
    currency: 'USD',
    unpriced: false,
    usage_complete: true,
    payload_captured: false,
    started_at: '2026-01-01T12:00:00Z',
    completed_at: '2026-01-01T12:00:01Z'
  },
  {
    id: 'req-2',
    route: 'billing-summary',
    operation: 'generation',
    surface: 'openai-responses',
    status_code: 502,
    error_class: 'upstream_error',
    attempt_count: 2,
    first_byte_ms: 250,
    total_latency_ms: 910,
    input_tokens: 300,
    output_tokens: 0,
    cached_input_tokens: 10,
    cache_write_input_tokens: 0,
    estimated_cost: '0.0005',
    currency: 'USD',
    unpriced: false,
    usage_complete: true,
    payload_captured: true,
    started_at: '2026-01-01T12:05:00Z',
    completed_at: '2026-01-01T12:05:01Z'
  }
];

describe('RequestResultsList accessible names', () => {
  it('aligns mobile card and desktop table link accessible names with visible labels', async () => {
    serve(() => json({ items: sampleRequests, next_cursor: null }), ['read', 'usage']);
    const listState = requestUrl.state(new URLSearchParams('status_code=200'));

    const { target, value: component } = mountState(
      ({ target }) => {
        const requests = createQuery(() => ({
          queryKey: ['requests', 'populated-mobile'],
          queryFn: ({ signal }) => listRequests({ limit: 50 }, signal)
        }));
        return mount(RequestResultsList, {
          target,
          props: {
            requests,
            listState,
            queryProblem: null,
            exporting: false,
            exportError: '',
            pollInterval: false,
            onPollChange: () => {},
            onExport: () => {}
          },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.querySelectorAll('.mobile-results li')).toHaveLength(2);
    });

    const desktopLinks = [...target.querySelectorAll<HTMLAnchorElement>('.desktop-results a.table-link')];
    expect(desktopLinks).toHaveLength(2);
    for (const [index, link] of desktopLinks.entries()) {
      const id = sampleRequests[index].id;
      expect(visibleLabel(link)).toBe('View');
      expect(accessibleName(link)).toBe(`View request ${id}`);
      expect(accessibleName(link).startsWith(visibleLabel(link))).toBe(true);
    }

    const mobileLinks = [...target.querySelectorAll<HTMLAnchorElement>('.mobile-results a')];
    expect(mobileLinks).toHaveLength(2);
    for (const [index, link] of mobileLinks.entries()) {
      const id = sampleRequests[index].id;
      expect(visibleLabel(link)).toBe('View timeline');
      expect(accessibleName(link)).toBe(`View timeline for request ${id}`);
      expect(accessibleName(link).startsWith(visibleLabel(link))).toBe(true);
    }

    expect(labelContentNameMismatches(target)).toEqual([]);
  });

  it('renders compact cache_result badges in desktop and mobile rows when present', async () => {
    const withCache = [
      { ...sampleRequests[0], cache_result: 'semantic-hit' },
      { ...sampleRequests[1], cache_result: 'bypass' }
    ];
    serve(() => json({ items: withCache, next_cursor: null }), ['read', 'usage']);
    const listState = requestUrl.state(new URLSearchParams());

    const { target, value: component } = mountState(
      ({ target }) => {
        const requests = createQuery(() => ({
          queryKey: ['requests', 'cache-badges'],
          queryFn: ({ signal }) => listRequests({ limit: 50 }, signal)
        }));
        return mount(RequestResultsList, {
          target,
          props: {
            requests,
            listState,
            queryProblem: null,
            exporting: false,
            exportError: '',
            pollInterval: false,
            onPollChange: () => {},
            onExport: () => {}
          },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      const desktopBadges = [...target.querySelectorAll('.desktop-results .badge')].map((el) => el.textContent?.trim());
      expect(desktopBadges).toContain('Cache: semantic-hit');
      expect(desktopBadges).toContain('Cache: bypass');
    });

    const mobileBadges = [...target.querySelectorAll('.mobile-results .badge')].map((el) => el.textContent?.trim());
    expect(mobileBadges).toContain('Cache: semantic-hit');
    expect(mobileBadges).toContain('Cache: bypass');
  });
});
