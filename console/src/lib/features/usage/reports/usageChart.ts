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

export type ChartScale = 'count' | 'currency' | 'latency' | 'rate' | 'score';

export type MetricChartPoint = { readonly bucket: string; readonly value: number | null };

export type ChartGeometry = {
  readonly coordinates: readonly ChartCoordinate[];
  readonly segments: readonly ChartSegment[];
  readonly polyline: string;
  readonly area: string;
  readonly ticks: readonly { readonly y: number; readonly value: number }[];
  readonly zeroY: number | null;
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

function scaleRange(
  values: readonly (number | null)[],
  scale: ChartScale
): { min: number; max: number; step: number; signed: boolean } {
  if (scale === 'score') {
    return { min: -10, max: 10, step: 5, signed: true };
  }

  const finite = values.filter((value): value is number => value !== null && Number.isFinite(value) && value >= 0);
  const maximum = finite.length > 0 ? Math.max(...finite) : 0;

  switch (scale) {
    case 'count': {
      const step = Math.max(1, Math.ceil(Math.max(1, maximum) / 4));
      return { min: 0, max: step * 4, step, signed: false };
    }
    case 'currency': {
      if (maximum <= 0) return { min: 0, max: 1, step: 0.25, signed: false };
      const step = niceStep(maximum / 4);
      return { min: 0, max: step * 4, step, signed: false };
    }
    case 'latency': {
      if (maximum <= 0) return { min: 0, max: 100, step: 25, signed: false };
      const step = Math.max(1, niceStep(maximum / 4));
      return { min: 0, max: step * 4, step, signed: false };
    }
    case 'rate': {
      if (maximum <= 0) return { min: 0, max: 0.2, step: 0.05, signed: false };
      const step = Math.min(0.25, niceStep(Math.min(1, maximum) / 4));
      const ceiling = Math.min(1, step * 4);
      return { min: 0, max: ceiling, step: ceiling / 4, signed: false };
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
  const { min, max, step, signed } = scaleRange(
    points.map((point) => point.value),
    scale
  );
  const valueSpan = Math.max(1e-9, max - min);
  const times = points.map((point) => Date.parse(point.bucket));
  const first = times[0];
  const span = times.length > 0 && times.every(Number.isFinite) ? (times.at(-1) ?? first) - first : Number.NaN;
  const zeroY = signed ? bounds.top + ((max - 0) / valueSpan) * height : null;
  const baseline = zeroY ?? bounds.top + height;

  const coordinates: ChartCoordinate[] = points.map((point, index) => {
    const x = bounds.left + width * (span > 0 ? (times[index] - first) / span : index / Math.max(1, points.length - 1));
    if (point.value === null || !Number.isFinite(point.value)) {
      return { x, y: null };
    }
    const clamped = Math.max(min, Math.min(max, point.value));
    const y = bounds.top + ((max - clamped) / valueSpan) * height;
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
      value: max - step * index
    })),
    zeroY
  };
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
