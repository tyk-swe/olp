import { describe, expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import UsagePage from './UsagePage.svelte';

const goto = vi.hoisted(() => vi.fn<(destination: string) => void>());
vi.mock('$app/navigation', () => ({ goto }));
vi.mock('$app/state', () => ({
  page: {
    url: new URL(
      'http://console.test/usage?start=2026-10-01T00:00:00.000Z&end=2026-10-02T00:00:00.000Z&dimension=route&granularity=hour'
    )
  }
}));

const usageSummaryPayload = {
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
  charge: '12.50',
  estimated_cost: '12.50',
  currency: 'USD',
  uncharged_attempt_count: 0,
  unpriced_count: 0,
  incomplete_count: 0,
  complete: true,
  estimated_attempt_count: 0,
  estimated_input_tokens: '0',
  reported_input_tokens: '0',
  coverage: { approximate: false, range_complete: true, excluded_partial_aggregate_boundaries: 0 },
  request_metadata_gap_events: 0,
  uncertain_request_metadata_gap_count: 0,
  request_metadata_consumer: { state: 'healthy', lag_events: 0, pending_events: 0 }
};

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

describe('UsagePage Refresh busy state', () => {
  it('keeps Refresh busy while secondary telemetry and cache queries are fetching and clears once all settle', async () => {
    const telemetryPending = deferred<Response>();
    const breakdownPending = deferred<Response>();
    const cachePending = deferred<Response>();

    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/usage/summary') {
          return json(usageSummaryPayload);
        }
        if (path === '/api/v1/usage/time-series') {
          return json({ items: [] });
        }
        if (path === '/api/v1/usage/breakdown') {
          return json({ items: [] });
        }
        if (path === '/api/v1/usage/unpriced-breakdown') {
          return json({ items: [] });
        }
        if (path === '/api/v1/routes') {
          return json({ items: [] });
        }
        if (path === '/api/v1/usage/telemetry') {
          return telemetryPending.promise;
        }
        if (path === '/api/v1/usage/telemetry/breakdown') {
          return breakdownPending.promise;
        }
        if (path === '/api/v1/cache/statistics') {
          return cachePending.promise;
        }
        return json({ items: [] });
      },
      ['read', 'usage']
    );

    const { target } = mountWithState(UsagePage, {}, { attach: true });

    // Wait for base usage report to render while secondary queries are still in flight
    await eventually(() => {
      expect(target.textContent).toContain('$12.50');
    });

    const refreshButton = [...target.querySelectorAll('button')].find(
      (button) => button.textContent?.trim() === 'Refresh'
    );
    expect(refreshButton).toBeDefined();
    expect(refreshButton?.getAttribute('aria-busy')).toBe('true');

    // Resolving telemetry alone keeps Refresh busy because telemetryBreakdown and cacheStats are still pending
    telemetryPending.resolve(
      json({
        summary: {
          request_count: 100,
          error_count: 0,
          error_rate: 0,
          mean_latency_ms: 120,
          p50_latency_ms: 100,
          p95_latency_ms: 240,
          p95_ttft_ms: 50,
          mean_output_tps: 40
        },
        items: [],
        coverage: { range_complete: true, retention_days: 30, retained_since: '2026-09-02T00:00:00Z' }
      })
    );
    await eventually(() => {
      expect(target.textContent).toContain('240 ms');
    });
    expect(refreshButton?.getAttribute('aria-busy')).toBe('true');

    // Resolving telemetryBreakdown alone keeps Refresh busy because cacheStats is still pending
    breakdownPending.resolve(
      json({
        items: [],
        coverage: { range_complete: true, retention_days: 30, retained_since: '2026-09-02T00:00:00Z' }
      })
    );
    await eventually(() => {
      expect(target.textContent).not.toContain('Loading telemetry');
    });
    expect(refreshButton?.getAttribute('aria-busy')).toBe('true');

    // Resolving cacheStats clears the Refresh busy state
    cachePending.resolve(
      json({
        configured: true,
        requests: 0,
        exact_hits: 0,
        semantic_hits: 0,
        hits: 0,
        misses: 0,
        bypasses: 0,
        hit_rate: 0,
        avoided_costs: []
      })
    );
    await eventually(() => {
      expect(refreshButton?.getAttribute('aria-busy')).toBeNull();
    });
  });
});
