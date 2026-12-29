import { describe, expect, it } from 'vitest';
import { buildMetricChart, usagePointCost, usagePointTokens } from './usageChart.js';

const bounds = { width: 640, height: 260, left: 60, right: 16, top: 12, bottom: 36 };

describe('buildMetricChart scaling and null handling', () => {
  it('scales sub-cent decimal currency without inflating to integer ticks', () => {
    const chart = buildMetricChart(
      [
        { bucket: '2026-06-01T00:00:00Z', value: 0.0005 },
        { bucket: '2026-06-01T01:00:00Z', value: 0.0018 }
      ],
      bounds,
      'currency'
    );

    expect(chart.ticks[0].value).toBeCloseTo(0.002, 6);
    expect(chart.ticks[4].value).toBe(0);
    expect(chart.coordinates.every((coord) => Number.isFinite(coord.x) && Number.isFinite(coord.y))).toBe(true);
    expect(chart.segments).toHaveLength(1);
    expect(chart.segments[0].polyline).not.toContain('NaN');
  });

  it('scales latency milliseconds with clean steps and splits segments around null buckets', () => {
    const chart = buildMetricChart(
      [
        { bucket: '2026-06-01T00:00:00Z', value: 120 },
        { bucket: '2026-06-01T01:00:00Z', value: 420 },
        { bucket: '2026-06-01T02:00:00Z', value: null },
        { bucket: '2026-06-01T03:00:00Z', value: 310 }
      ],
      bounds,
      'latency'
    );

    expect(chart.ticks[0].value).toBe(800);
    expect(chart.ticks[4].value).toBe(0);
    expect(chart.coordinates[2].y).toBeNull();
    expect(chart.segments).toHaveLength(2);
    expect(chart.segments[0].area).not.toBe('');
    expect(chart.segments[1].area).toBe('');
    expect(chart.segments.every((segment) => !segment.polyline.includes('NaN') && !segment.area.includes('NaN'))).toBe(
      true
    );
  });

  it('caps percentage error-rate scaling at 100% (1.0) and handles all-null series safely', () => {
    const highErrors = buildMetricChart(
      [
        { bucket: '2026-06-01T00:00:00Z', value: 0.1 },
        { bucket: '2026-06-01T01:00:00Z', value: 0.95 }
      ],
      bounds,
      'rate'
    );
    expect(highErrors.ticks[0].value).toBeLessThanOrEqual(1);
    expect(highErrors.ticks[0].value).toBe(1);

    const allNull = buildMetricChart(
      [
        { bucket: '2026-06-01T00:00:00Z', value: null },
        { bucket: '2026-06-01T01:00:00Z', value: null }
      ],
      bounds,
      'latency'
    );
    expect(allNull.segments).toHaveLength(0);
    expect(allNull.coordinates.every((coord) => Number.isFinite(coord.x) && coord.y === null)).toBe(true);
    expect(allNull.ticks[0].value).toBe(100);
  });

  it('parses usage point tokens and cost safely', () => {
    expect(usagePointTokens({ input_tokens: '1200', output_tokens: '350' })).toBe(1550);
    expect(usagePointCost({ estimated_cost: '0.0045' })).toBeCloseTo(0.0045, 6);
    expect(usagePointCost({ estimated_cost: null })).toBeNull();
  });

  it('plots signed -10 to +10 scores with a zero reference line and splits segments on unrated buckets', () => {
    const chart = buildMetricChart(
      [
        { bucket: '2026-06-01T00:00:00Z', value: 10 },
        { bucket: '2026-06-01T01:00:00Z', value: 0 },
        { bucket: '2026-06-01T02:00:00Z', value: null },
        { bucket: '2026-06-01T03:00:00Z', value: -5 },
        { bucket: '2026-06-01T04:00:00Z', value: -10 }
      ],
      bounds,
      'score'
    );

    const innerHeight = bounds.height - bounds.top - bounds.bottom;
    expect(chart.ticks.map((tick) => tick.value)).toEqual([10, 5, 0, -5, -10]);
    expect(chart.zeroY).toBeCloseTo(bounds.top + innerHeight / 2, 6);
    expect(chart.coordinates[0].y).toBeCloseTo(bounds.top, 6);
    expect(chart.coordinates[1].y).toBeCloseTo(chart.zeroY!, 6);
    expect(chart.coordinates[2].y).toBeNull();
    expect(chart.coordinates[3].y).toBeCloseTo(bounds.top + innerHeight * 0.75, 6);
    expect(chart.coordinates[4].y).toBeCloseTo(bounds.top + innerHeight, 6);
    expect(chart.segments).toHaveLength(2);
    expect(chart.segments[0].area).toContain(`,${chart.zeroY}`);
    expect(chart.segments[1].area).toContain(`,${chart.zeroY}`);
  });
});
