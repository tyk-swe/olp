import { createQuery } from '@tanstack/svelte-query';
import { getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { cacheStatistics, cacheStatisticsFilters, type CacheStatistics } from '#lib/features/usage/usage.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountState } from '#test/mount.js';
import ResponseCacheSummary from './ResponseCacheSummary.svelte';
import type { UsageState } from './usageState.js';

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

const appliedState: UsageState = {
  filters: {
    start: '2026-12-17T08:00:00.000Z',
    end: '2026-12-24T08:00:00.000Z',
    project_id: '123e4567-e89b-12d3-a456-426614174000',
    route: 'support-chat',
    model: 'gpt-4o',
    operation: 'generation'
  },
  dimension: 'route',
  granularity: 'day'
};

const sampleStats: CacheStatistics = {
  configured: true,
  requests: 200,
  exact_hits: 60,
  semantic_hits: 25,
  hits: 85,
  misses: 95,
  bypasses: 20,
  hit_rate: 0.425,
  avoided_costs: [
    { currency: 'USD', amount: '14.25' },
    { currency: 'EUR', amount: '3.50' }
  ]
};

describe('ResponseCacheSummary', () => {
  it('displays hit rate, outcome counts, avoided costs by currency, and scoped Request History links', async () => {
    serve(routes({ 'GET /api/v1/cache/statistics': sampleStats }), ['read', 'usage']);

    const { target, value: component } = mountState(
      ({ target }) => {
        const query = createQuery(() => ({
          queryKey: ['usage', 'cache-statistics', 'test-populated'],
          queryFn: ({ signal }) => cacheStatistics(cacheStatisticsFilters(appliedState.filters), signal)
        }));
        return mount(ResponseCacheSummary, {
          target,
          props: { query, applied: appliedState },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.textContent).toContain('42.5%');
    });

    expect(target.textContent).toContain('Response cache ROI');
    expect(target.textContent).toContain('Gateway response cache');
    expect(target.textContent).toContain('$14.25');
    expect(target.textContent).toContain('€3.50');
    expect(target.textContent).toContain('85 hits of 200 cacheable requests');

    const links = [...target.querySelectorAll<HTMLAnchorElement>('a')];
    const hrefFor = (cacheResult: string) =>
      links
        .find((anchor) => (anchor.getAttribute('href') ?? '').includes(`cache_result=${cacheResult}`))
        ?.getAttribute('href');

    for (const outcome of ['any_hit', 'hit', 'semantic-hit', 'miss', 'bypass']) {
      const href = hrefFor(outcome);
      expect(href).toBeDefined();
      expect(href).toContain('/requests?');
      expect(href).toContain('project_id=123e4567-e89b-12d3-a456-426614174000');
      expect(href).toContain('route=support-chat');
      expect(href).toContain('model=gpt-4o');
      expect(href).toContain('operation=generation');
      expect(href).toContain('started_after=2026-12-17T08%3A00%3A00.000Z');
      expect(href).toContain('started_before=2026-12-24T08%3A00%3A00.000Z');
    }
  });

  it('shows unconfigured badge and omits Request History links when user lacks request permissions', async () => {
    serve(
      routes({
        'GET /api/v1/cache/statistics': {
          configured: false,
          requests: 0,
          exact_hits: 0,
          semantic_hits: 0,
          hits: 0,
          misses: 0,
          bypasses: 0,
          hit_rate: 0,
          avoided_costs: []
        }
      }),
      ['read']
    );

    const { target, value: component } = mountState(
      ({ target }) => {
        const query = createQuery(() => ({
          queryKey: ['usage', 'cache-statistics', 'test-unconfigured'],
          queryFn: ({ signal }) => cacheStatistics(cacheStatisticsFilters(appliedState.filters), signal)
        }));
        return mount(ResponseCacheSummary, {
          target,
          props: { query, applied: appliedState },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.textContent).toContain('Not configured');
    });

    expect(target.textContent).toContain('No avoided provider cost recorded in this window');
    expect(target.querySelectorAll('a')).toHaveLength(0);
  });
});
