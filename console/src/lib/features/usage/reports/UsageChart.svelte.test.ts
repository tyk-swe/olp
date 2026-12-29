import { describe, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import type { CreateQueryResult } from '@tanstack/svelte-query';
import type { UsageFeedback, UsagePoint, UsageTelemetry } from '#lib/domain/usage/api.js';
import { routes, serve } from '#lib/session/test/transport.js';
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

  it('keeps the readout link mounted when Tab moves focus from the scrubber to the readout link and dismisses on external focusout', () => {
    serve(routes({}), ['read', 'usage']);
    const points = [
      makePoint({ bucket: '2026-06-01T10:00:00Z', request_count: 100 }),
      makePoint({ bucket: '2026-06-01T11:00:00Z', request_count: 250 })
    ];
    const { target } = mountWithState(
      UsageChart,
      { points, granularity: 'hour', applied: sampleApplied },
      { attach: true }
    );

    const interactive = target.querySelector('.chart-interactive') as HTMLDivElement | null;
    const chart = target.querySelector('.chart') as HTMLDivElement | null;
    const readout = target.querySelector('.readout') as HTMLDivElement | null;
    const scrubber = target.querySelector('.chart-scrubber') as HTMLInputElement | null;
    expect(interactive).not.toBeNull();
    expect(chart).not.toBeNull();
    expect(readout).not.toBeNull();
    expect(scrubber).not.toBeNull();
    expect(interactive!.contains(chart)).toBe(true);
    expect(interactive!.contains(readout)).toBe(true);
    // .chart precedes .readout in DOM order so forward Tab reaches .readout-link directly
    expect(Boolean(chart!.compareDocumentPosition(readout!) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);

    scrubber!.focus();
    scrubber!.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
    flushSync();

    const readoutLink = target.querySelector('.readout-link') as HTMLAnchorElement | null;
    expect(readoutLink).not.toBeNull();
    expect(readoutLink!.textContent?.trim()).toBe('View requests');

    // Moving keyboard focus from scrubber to readout link keeps the link mounted
    scrubber!.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: readoutLink }));
    readoutLink!.focus();
    flushSync();
    expect(target.querySelector('.readout-link')).toBe(readoutLink);
    expect(document.activeElement).toBe(readoutLink);

    // Moving focus outside the interactive container dismisses the readout
    const outsideButton = document.createElement('button');
    target.append(outsideButton);
    readoutLink!.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: outsideButton }));
    outsideButton.focus();
    flushSync();
    expect(target.querySelector('.readout-link')).toBeNull();
    expect(readout!.textContent).toContain('Hover or focus chart to inspect buckets');
  });

  it('keeps the readout link mounted when moving the pointer from the chart to the readout and dismisses on wrapper pointerleave', () => {
    serve(routes({}), ['read', 'usage']);
    const points = [
      makePoint({ bucket: '2026-06-01T10:00:00Z', request_count: 100 }),
      makePoint({ bucket: '2026-06-01T11:00:00Z', request_count: 250 })
    ];
    const { target } = mountWithState(
      UsageChart,
      { points, granularity: 'hour', applied: sampleApplied },
      { attach: true }
    );

    const interactive = target.querySelector('.chart-interactive') as HTMLDivElement;
    const chart = target.querySelector('.chart') as HTMLDivElement;
    const scrubber = target.querySelector('.chart-scrubber') as HTMLInputElement;
    vi.spyOn(chart, 'getBoundingClientRect').mockReturnValue({
      x: 0,
      y: 0,
      left: 0,
      top: 0,
      right: 640,
      bottom: 260,
      width: 640,
      height: 260,
      toJSON: () => ({})
    });

    interactive.dispatchEvent(new Event('pointerenter'));
    chart.dispatchEvent(new MouseEvent('pointermove', { bubbles: true, clientX: 60 }));
    flushSync();

    const readoutLink = target.querySelector('.readout-link') as HTMLAnchorElement | null;
    expect(readoutLink).not.toBeNull();

    // Leaving .chart into sibling .readout inside .chart-interactive keeps the link mounted
    chart.dispatchEvent(new Event('pointerleave'));
    flushSync();
    expect(target.querySelector('.readout-link')).toBe(readoutLink);

    // Safari/WebKit click on <a> can emit focusout with null relatedTarget while pointer is inside
    scrubber.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: null }));
    flushSync();
    expect(target.querySelector('.readout-link')).toBe(readoutLink);

    // Leaving .chart-interactive while focus is inside keeps the readout mounted
    readoutLink!.focus();
    interactive.dispatchEvent(new Event('pointerleave'));
    flushSync();
    expect(target.querySelector('.readout-link')).toBe(readoutLink);

    // Leaving .chart-interactive when focus is outside dismisses the readout
    readoutLink!.blur();
    interactive.dispatchEvent(new Event('pointerenter'));
    interactive.dispatchEvent(new Event('pointerleave'));
    flushSync();
    expect(target.querySelector('.readout-link')).toBeNull();
  });

  it('dismisses the readout on Escape and restores focus to the scrubber when Escape runs from the readout link', () => {
    serve(routes({}), ['read', 'usage']);
    const points = [
      makePoint({ bucket: '2026-06-01T10:00:00Z', request_count: 100 }),
      makePoint({ bucket: '2026-06-01T11:00:00Z', request_count: 250 })
    ];
    const { target } = mountWithState(
      UsageChart,
      { points, granularity: 'hour', applied: sampleApplied },
      { attach: true }
    );

    const scrubber = target.querySelector('.chart-scrubber') as HTMLInputElement;
    scrubber.focus();
    scrubber.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
    flushSync();

    const readoutLink = target.querySelector('.readout-link') as HTMLAnchorElement;
    expect(readoutLink).not.toBeNull();
    readoutLink.focus();
    expect(document.activeElement).toBe(readoutLink);

    readoutLink.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    flushSync();

    expect(target.querySelector('.readout-link')).toBeNull();
    expect(document.activeElement).toBe(scrubber);

    // Selecting again and pressing Escape directly on the scrubber also dismisses and keeps focus on the scrubber
    scrubber.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
    flushSync();
    expect(target.querySelector('.readout-link')).not.toBeNull();

    scrubber.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    flushSync();
    expect(target.querySelector('.readout-link')).toBeNull();
    expect(document.activeElement).toBe(scrubber);
  });

  it('omits the readout link when the user cannot view requests or applied state is absent', () => {
    serve(routes({}), []);
    const points = [makePoint({ bucket: '2026-06-01T10:00:00Z', request_count: 100 })];
    const { target } = mountWithState(
      UsageChart,
      { points, granularity: 'hour', applied: sampleApplied },
      { attach: true }
    );

    const scrubber = target.querySelector('.chart-scrubber') as HTMLInputElement;
    scrubber.focus();
    scrubber.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
    flushSync();

    expect(target.querySelector('.readout')?.textContent).toContain('100 req');
    expect(target.querySelector('.readout-link')).toBeNull();
  });

  it('plots signed feedback scores with a zero reference line, gaps for unrated buckets, retention notice, and keyboard scrubber drill-down', () => {
    serve(routes({}), ['read', 'usage']);
    const points = [
      makePoint({ bucket: '2026-06-01T10:00:00Z', request_count: 100 }),
      makePoint({ bucket: '2026-06-01T11:00:00Z', request_count: 120 }),
      makePoint({ bucket: '2026-06-01T12:00:00Z', request_count: 90 })
    ];
    const feedback = {
      data: {
        summary: { feedback_count: 5, rated_request_count: 4, weighted_score: 2.5 },
        distribution: {
          negative_count: 1,
          neutral_count: 0,
          positive_count: 4,
          buckets: [
            { label: '-10 to -5', min: -10, max: -5, count: 1 },
            { label: '-5 to 0', min: -5, max: 0, count: 0 },
            { label: '0', min: 0, max: 0, count: 0 },
            { label: '0 to +5', min: 0, max: 5, count: 2 },
            { label: '+5 to +10', min: 5, max: 10, count: 2 }
          ]
        },
        items: [
          { bucket: '2026-06-01T10:00:00Z', feedback_count: 3, rated_request_count: 2, weighted_score: 6.5 },
          // 11:00 is intentionally omitted to verify unrated bucket gap rendering
          { bucket: '2026-06-01T12:00:00Z', feedback_count: 2, rated_request_count: 2, weighted_score: -4.0 }
        ],
        coverage: { range_complete: false, retention_days: 30, retained_since: '2026-05-02T00:00:00Z' }
      },
      error: null,
      isPending: false,
      isError: false,
      isSuccess: true,
      isFetching: false,
      refetch: vi.fn()
    } as unknown as CreateQueryResult<UsageFeedback>;

    const { target } = mountWithState(
      UsageChart,
      { points, feedback, metric: 'feedback', granularity: 'hour', applied: sampleApplied },
      { attach: true }
    );

    expect(target.querySelector('#usage-chart-title')?.textContent).toBe('Weighted feedback per hour');
    expect(target.querySelector('.zero-line')).not.toBeNull();
    expect(target.querySelectorAll('polyline.series')).toHaveLength(2);
    expect(target.querySelectorAll('circle.point')).toHaveLength(2);
    expect(target.textContent).toContain('Feedback covers the last 30 days');

    const axisLabels = [...target.querySelectorAll('text.axis-label')].map((el) => el.textContent?.trim());
    expect(axisLabels.slice(0, 5)).toEqual(['+10', '+5', '0', '-5', '-10']);

    const scrubber = target.querySelector('.chart-scrubber') as HTMLInputElement;
    scrubber.focus();
    // Bucket 0: rated (+6.5)
    scrubber.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
    flushSync();
    expect(target.querySelector('.readout')?.textContent).toContain('score +6.5');
    const link = target.querySelector('.readout-link') as HTMLAnchorElement;
    expect(link?.textContent?.trim()).toBe('View rated requests');
    expect(link?.getAttribute('href')).toContain('has_feedback=true');

    // Bucket 1: unrated gap
    scrubber.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
    flushSync();
    expect(target.querySelector('.readout')?.textContent).toContain('No feedback in this bucket');
    expect(target.querySelector('.readout-link')).toBeNull();

    // Bucket 2: negative score (-4)
    scrubber.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
    flushSync();
    expect(target.querySelector('.readout')?.textContent).toContain('score -4');
  });
});
