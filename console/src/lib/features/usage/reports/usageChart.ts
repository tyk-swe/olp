import type { UsagePoint } from '#lib/domain/usage/api.js';

export type ChartBounds = {
  readonly width: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly bottom: number;
};

export type ChartCoordinate = { readonly x: number; readonly y: number | null };

export type ChartSegment = { readonly polyline: string; readonly area: string };

export type ChartScale = 'count' | 'currency' | 'latency' | 'rate';

export type MetricChartPoint = { readonly bucket: string; readonly value: number | null };

export type ChartGeometry = {
  readonly coordinates: readonly ChartCoordinate[];
  readonly segments: readonly ChartSegment[];
  readonly polyline: string;
  readonly area: string;
  readonly ticks: readonly { readonly y: number; readonly value: number }[];
};

export function usagePointTokens(point: Pick<UsagePoint, 'input_tokens' | 'output_tokens'>): number {
  const input = Number(point.input_tokens);
  const output = Number(point.output_tokens);
  return (Number.isFinite(input) ? input : 0) + (Number.isFinite(output) ? output : 0);
}

export function usagePointCost(point: Pick<UsagePoint, 'estimated_cost'>): number | null {
  if (point.estimated_cost === null || point.estimated_cost === undefined || point.estimated_cost.trim() === '') {
    return null;
  }
  const value = Number(point.estimated_cost);
  return Number.isFinite(value) && value >= 0 ? value : null;
}

function niceStep(raw: number): number {
  if (!Number.isFinite(raw) || raw <= 0) return 1;
  const exponent = Math.floor(Math.log10(raw));
  const magnitude = 10 ** exponent;
  const fraction = raw / magnitude;
  if (fraction <= 1) return magnitude;
  if (fraction <= 2) return 2 * magnitude;
  if (fraction <= 2.5) return 2.5 * magnitude;
  if (fraction <= 5) return 5 * magnitude;
  return 10 * magnitude;
}

function scaleCeiling(values: readonly (number | null)[], scale: ChartScale): { step: number; ceiling: number } {
  const finite = values.filter((value): value is number => value !== null && Number.isFinite(value) && value >= 0);
  const maximum = finite.length > 0 ? Math.max(...finite) : 0;

  switch (scale) {
    case 'count': {
      const step = Math.max(1, Math.ceil(Math.max(1, maximum) / 4));
      return { step, ceiling: step * 4 };
    }
    case 'currency': {
      if (maximum <= 0) return { step: 0.25, ceiling: 1 };
      const step = niceStep(maximum / 4);
      return { step, ceiling: step * 4 };
    }
    case 'latency': {
      if (maximum <= 0) return { step: 25, ceiling: 100 };
      const step = Math.max(1, niceStep(maximum / 4));
      return { step, ceiling: step * 4 };
    }
    case 'rate': {
      if (maximum <= 0) return { step: 0.05, ceiling: 0.2 };
      const step = Math.min(0.25, niceStep(Math.min(1, maximum) / 4));
      const ceiling = Math.min(1, step * 4);
      return { step: ceiling / 4, ceiling };
    }
  }
}

export function buildMetricChart(
  points: readonly MetricChartPoint[],
  bounds: ChartBounds,
  scale: ChartScale
): ChartGeometry {
  const width = Math.max(1, bounds.width - bounds.left - bounds.right);
  const height = Math.max(1, bounds.height - bounds.top - bounds.bottom);
  const { step, ceiling } = scaleCeiling(
    points.map((point) => point.value),
    scale
  );
  const times = points.map((point) => Date.parse(point.bucket));
  const first = times[0];
  const span = times.length > 0 && times.every(Number.isFinite) ? (times.at(-1) ?? first) - first : Number.NaN;
  const baseline = bounds.top + height;

  const coordinates: ChartCoordinate[] = points.map((point, index) => {
    const x = bounds.left + width * (span > 0 ? (times[index] - first) / span : index / Math.max(1, points.length - 1));
    if (point.value === null || !Number.isFinite(point.value)) {
      return { x, y: null };
    }
    const clamped = Math.max(0, Math.min(ceiling, point.value));
    const y = bounds.top + height - (clamped * height) / ceiling;
    return { x, y };
  });

  const segments: ChartSegment[] = [];
  let run: { x: number; y: number }[] = [];
  const flushRun = () => {
    if (run.length === 0) return;
    const polyline = run.map(({ x, y }) => `${x},${y}`).join(' ');
    const area = run.length > 1 ? `${run[0].x},${baseline} ${polyline} ${run[run.length - 1].x},${baseline}` : '';
    segments.push({ polyline, area });
    run = [];
  };
  for (const coord of coordinates) {
    if (coord.y === null) {
      flushRun();
    } else {
      run.push({ x: coord.x, y: coord.y });
    }
  }
  flushRun();

  return {
    coordinates,
    segments,
    polyline: segments.length === 1 ? segments[0].polyline : segments.map((segment) => segment.polyline).join(' '),
    area: segments.length === 1 ? segments[0].area : '',
    ticks: Array.from({ length: 5 }, (_, index) => ({
      y: bounds.top + (index * height) / 4,
      value: step * (4 - index)
    }))
  };
}

export function buildUsageChart(points: readonly UsagePoint[], bounds: ChartBounds): ChartGeometry {
  return buildMetricChart(
    points.map((point) => ({ bucket: point.bucket, value: point.request_count })),
    bounds,
    'count'
  );
}

export function nearestCoordinateIndex(coordinates: readonly ChartCoordinate[], targetX: number): number {
  let best = 0;
  let bestDistance = Math.abs(coordinates[0].x - targetX);
  for (let index = 1; index < coordinates.length; index += 1) {
    const distance = Math.abs(coordinates[index].x - targetX);
    if (distance < bestDistance) {
      best = index;
      bestDistance = distance;
    }
  }
  return best;
}

export function stepBucketIndex(
  current: number | null,
  total: number,
  key: string
): { handled: boolean; next: number | null } {
  if (!total) return { handled: false, next: current };
  if (key === 'ArrowRight') return { handled: true, next: current === null ? 0 : Math.min(total - 1, current + 1) };
  if (key === 'ArrowLeft') return { handled: true, next: current === null ? total - 1 : Math.max(0, current - 1) };
  if (key === 'Home') return { handled: true, next: 0 };
  if (key === 'End') return { handled: true, next: total - 1 };
  if (key === 'Escape') return { handled: true, next: null };
  return { handled: false, next: current };
}
