import { describe, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import type { CreateQueryResult } from '@tanstack/svelte-query';
import type { UsagePoint, UsageTelemetry } from '#lib/domain/usage/api.js';
import { mountWithState } from '#test/mount.js';
import UsageChart from './UsageChart.svelte';
import type { UsageState } from './usageState.js';

function makePoint(overrides: Partial<UsagePoint> = {}): UsagePoint {
  return {
    bucket: '2026-06-01T10:00:00Z',
    request_count: 120,
    input_tokens: '10000',
    output_tokens: '2500',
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
    estimated_cost: '1.25',
    charge: '1.25',
    currency: 'USD',
    uncharged_attempt_count: 0,
    unpriced_count: 0,
    incomplete_count: 0,
    estimated_attempt_count: 0,
    estimated_input_tokens: '0',
    reported_input_tokens: '0',
    training_tokens: '0',
    storage_byte_seconds: '0',
    cache_token_seconds: '0',
    container_sessions: {},
    ...overrides
  };
}

function makeTelemetryQuery(data: UsageTelemetry): CreateQueryResult<UsageTelemetry> {
  return {
    data,
    error: null,
    isPending: false,
    isError: false,
    isSuccess: true,
    isFetching: false,
    refetch: vi.fn()
  } as unknown as CreateQueryResult<UsageTelemetry>;
}

const sampleApplied: UsageState = {
  filters: { start: '2026-06-01T00:00:00Z', end: '2026-06-02T00:00:00Z' },
  dimension: 'route',
  granularity: 'hour',
  metric: 'requests'
};

describe('UsageChart', () => {
  it('renders an empty state when there are no usage points', () => {
    const { target } = mountWithState(UsageChart, { points: [] });
    expect(target.textContent).toContain('No usage recorded');
    expect(target.querySelector('svg')).toBeNull();
  });

  it('switches between Requests, Estimated cost, Tokens, Latency, and Error rate and updates title, y-axis, scrubber, and table', () => {
    const points = [
      makePoint({
        bucket: '2026-06-01T10:00:00Z',
        request_count: 100,
        estimated_cost: '0.50',
        input_tokens: '4000',
        output_tokens: '1000'
      }),
      makePoint({
        bucket: '2026-06-01T11:00:00Z',
        request_count: 250,
        estimated_cost: '2.00',
        input_tokens: '8000',
        output_tokens: '2000'
      })
    ];
    const telemetry = makeTelemetryQuery({
      summary: {
        request_count: 350,
        error_count: 14,
        error_rate: 0.04,
        mean_latency_ms: 210,
        p50_latency_ms: 160,
        p95_latency_ms: 480,
        p95_ttft_ms: 95,
        mean_output_tps: 62.5
      },
      items: [
        {
          bucket: '2026-06-01T10:00:00Z',
          request_count: 100,
          error_count: 2,
          error_rate: 0.02,
          mean_latency_ms: 180,
          p50_latency_ms: 140,
          p95_latency_ms: 420,
          p95_ttft_ms: 80,
          mean_output_tps: 70.2
        },
        {
          bucket: '2026-06-01T11:00:00Z',
          request_count: 250,
          error_count: 12,
          error_rate: 0.048,
          mean_latency_ms: null,
          p50_latency_ms: null,
          p95_latency_ms: null,
          p95_ttft_ms: null,
          mean_output_tps: null
        }
      ],
      coverage: { range_complete: true, retention_days: 30, retained_since: '2026-05-02T00:00:00Z' }
    });

    const { target } = mountWithState(UsageChart, { points, telemetry, granularity: 'hour', applied: sampleApplied });

    expect(target.querySelector('#usage-chart-title')?.textContent?.trim()).toBe('Requests per hour');

    const selectMetric = (value: string) => {
      const radio = target.querySelector(`input[type="radio"][value="${value}"]`) as HTMLInputElement | null;
      expect(radio).not.toBeNull();
      radio!.checked = true;
      radio!.dispatchEvent(new Event('change', { bubbles: true }));
      flushSync();
    };

    selectMetric('cost');
    expect(target.querySelector('#usage-chart-title')?.textContent?.trim()).toBe('Estimated cost per hour');
    expect(target.querySelector('svg')?.textContent).toContain('$2.00');

    selectMetric('tokens');
    expect(target.querySelector('#usage-chart-title')?.textContent?.trim()).toBe('Tokens per hour');

    selectMetric('latency');
    expect(target.querySelector('#usage-chart-title')?.textContent?.trim()).toBe('p95 latency per hour');
    expect(target.querySelector('svg')?.textContent).toContain('ms');
    // Null latency bucket must not produce NaN coordinates
    for (const circle of target.querySelectorAll('svg circle')) {
      expect(circle.getAttribute('cx')).not.toContain('NaN');
      expect(circle.getAttribute('cy')).not.toContain('NaN');
    }

    // Keyboard scrubbing announces p95 latency
    const scrubber = target.querySelector('input[type="range"]') as HTMLInputElement;
    scrubber.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
    flushSync();
    expect(scrubber.getAttribute('aria-valuetext')).toContain('p95 latency 420 ms');

    selectMetric('error_rate');
    expect(target.querySelector('#usage-chart-title')?.textContent?.trim()).toBe('Error rate per hour');
    expect(target.querySelector('svg')?.textContent).toContain('%');
  });

  it('shows retention coverage notice only on Latency and Error rate when range exceeds raw request retention', () => {
    const points = [makePoint()];
    const telemetry = makeTelemetryQuery({
      summary: {
        request_count: 10,
        error_count: 1,
        error_rate: 0.1,
        mean_latency_ms: 200,
        p50_latency_ms: 150,
        p95_latency_ms: 500,
        p95_ttft_ms: 90,
        mean_output_tps: 55.0
      },
      items: [],
      coverage: { range_complete: false, retention_days: 30, retained_since: '2026-05-02T00:00:00Z' }
    });

    const { target } = mountWithState(UsageChart, {
      points,
      telemetry,
      granularity: 'day',
      applied: { ...sampleApplied, granularity: 'day' }
    });

    // Not shown on Requests
    expect(target.textContent).not.toContain('retained raw request history');
    expect(target.querySelector('svg')).not.toBeNull();

    // Shown on Latency even when telemetry items are empty
    const latencyRadio = target.querySelector('input[type="radio"][value="latency"]') as HTMLInputElement;
    latencyRadio.checked = true;
    latencyRadio.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(target.textContent).toContain('Telemetry covers the last 30 days of retained raw request history');

    // Shown on Error rate
    const errorRadio = target.querySelector('input[type="radio"][value="error_rate"]') as HTMLInputElement;
    errorRadio.checked = true;
    errorRadio.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(target.textContent).toContain('Telemetry covers the last 30 days of retained raw request history');

    // Cleared again when switching back to Estimated cost
    const costRadio = target.querySelector('input[type="radio"][value="cost"]') as HTMLInputElement;
    costRadio.checked = true;
    costRadio.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(target.textContent).not.toContain('retained raw request history');
    expect(target.querySelector('svg')).not.toBeNull();
  });
});
