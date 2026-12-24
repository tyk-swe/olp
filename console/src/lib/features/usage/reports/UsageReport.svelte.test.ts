import { describe, expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import type { UsageState } from './usageState.js';
import UsageReport from './UsageReport.svelte';

const baseRowFields = {
  request_count: 100,
  input_tokens: '1000',
  output_tokens: '500',
  cached_input_tokens: '0',
  cache_write_input_tokens: '0',
  cache_write_5m_input_tokens: '0',
  cache_write_1h_input_tokens: '0',
  audio_input_tokens: '0',
  cached_audio_input_tokens: '0',
  audio_output_tokens: '0',
  image_input_tokens: '0',
  cached_image_input_tokens: '0',
  image_output_tokens: '0',
  media_units: '0',
  allocated_commitment: '0',
  estimated_attempt_count: 0,
  estimated_input_tokens: '0',
  reported_input_tokens: '0',
  estimated_cost: '12.50',
  charge: '12.50',
  currency: 'USD',
  uncharged_attempt_count: 0,
  unpriced_count: 0,
  incomplete_count: 0
};

const baseSummary = {
  ...baseRowFields,
  complete: true,
  coverage: { approximate: false, excluded_partial_aggregate_boundaries: 0, range_complete: true },
  request_metadata_consumer: { lag_events: 0, pending_events: 0, state: 'healthy' },
  request_metadata_gap_events: 0,
  uncertain_request_metadata_gap_count: 0
};

function makeRow(dimension: string) {
  return { ...baseRowFields, dimension };
}

function makeApplied(dimension: UsageState['dimension'], filters: Partial<UsageState['filters']> = {}): UsageState {
  return {
    dimension,
    granularity: 'hour',
    filters: { start: '2026-12-23T08:00:00.000Z', end: '2026-12-24T08:00:00.000Z', ...filters }
  };
}

describe('UsageReport entity links and View requests actions', () => {
  it('links resolved routes, shows copy buttons, falls back for deleted routes, and builds View requests hrefs', async () => {
    serve(
      routes({
        'GET /api/v1/routes': { items: [{ id: 'route-uuid-1', slug: 'chat-prod-primary', state: 'active' }] },
        'GET /api/v1/usage/unpriced-breakdown': { items: [] }
      }),
      ['read', 'usage']
    );

    const { target } = mountWithState(UsageReport, {
      report: { summary: baseSummary, points: [], breakdown: [makeRow('chat-prod-primary'), makeRow('deleted-route')] },
      applied: makeApplied('route', { model: 'gpt-4o' })
    });

    await eventually(() => {
      const routeLink = [...target.querySelectorAll('a')].find(
        (anchor) => anchor.textContent?.trim() === 'chat-prod-primary'
      );
      expect(routeLink?.getAttribute('href')).toBe('/routes/route-uuid-1');
    });

    expect(target.querySelector('button[aria-label="Copy route ID route-uuid-1"]')).not.toBeNull();
    // Deleted route falls back to plain text + copy button
    const deletedLink = [...target.querySelectorAll('a')].find(
      (anchor) => anchor.textContent?.trim() === 'deleted-route'
    );
    expect(deletedLink).toBeUndefined();
    expect(target.querySelector('button[aria-label="Copy route deleted-route"]')).not.toBeNull();

    const viewRequestsLinks = [...target.querySelectorAll('a')].filter(
      (anchor) => anchor.textContent?.trim() === 'View requests'
    );
    expect(viewRequestsLinks).toHaveLength(2);
    const href = viewRequestsLinks[0].getAttribute('href') ?? '';
    expect(href).toContain('/requests?');
    expect(href).toContain('route=chat-prod-primary');
    expect(href).toContain('model=gpt-4o');
    expect(href).toContain('started_after=2026-12-23T08%3A00%3A00.000Z');
    expect(href).toContain('started_before=2026-12-24T08%3A00%3A00.000Z');
  });

  it('links API keys and projects while keeping system/unassigned sentinels as plain text', async () => {
    serve(
      routes({
        'GET /api/v1/api-keys': { items: [{ id: 'key-uuid-1', name: 'Production backend' }] },
        'GET /api/v1/usage/unpriced-breakdown': { items: [] }
      }),
      ['read', 'usage', 'keys']
    );

    const { target } = mountWithState(UsageReport, {
      report: { summary: baseSummary, points: [], breakdown: [makeRow('key-uuid-1'), makeRow('system')] },
      applied: makeApplied('api_key')
    });

    await eventually(() => {
      const keyLink = [...target.querySelectorAll('a')].find(
        (anchor) => anchor.textContent?.trim() === 'Production backend'
      );
      expect(keyLink?.getAttribute('href')).toBe('/keys/key-uuid-1');
    });

    const systemLink = [...target.querySelectorAll('a')].find((anchor) => anchor.textContent?.trim() === 'system');
    expect(systemLink).toBeUndefined();
    expect(target.textContent).toContain('system');
  });

  it('hides entity links and View requests when the user lacks permissions', () => {
    serve(routes({ 'GET /api/v1/usage/unpriced-breakdown': { items: [] } }), []);

    const { target } = mountWithState(UsageReport, {
      report: { summary: baseSummary, points: [], breakdown: [makeRow('session-abc')] },
      applied: makeApplied('session')
    });

    expect(target.querySelectorAll('a')).toHaveLength(0);
    expect(target.textContent).toContain('session-abc');
  });
});
