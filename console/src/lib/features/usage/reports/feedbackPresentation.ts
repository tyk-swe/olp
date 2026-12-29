import type { StatusTone } from '#lib/components/StatusBadge.svelte';
import type { UsageFeedbackPoint, UsagePoint } from '#lib/domain/usage/api.js';

export function mergeFeedbackBuckets(
  points: readonly Pick<UsagePoint, 'bucket'>[],
  rawFeedbackPoints: readonly UsageFeedbackPoint[]
): UsageFeedbackPoint[] {
  if (rawFeedbackPoints.length === 0) return [];
  if (points.length === 0) return [...rawFeedbackPoints];
  const byBucket = new Map<string, UsageFeedbackPoint>();
  for (const item of rawFeedbackPoints) {
    byBucket.set(item.bucket, item);
  }
  const merged: UsageFeedbackPoint[] = [];
  const seen = new Set<string>();
  for (const point of points) {
    seen.add(point.bucket);
    const match = byBucket.get(point.bucket);
    merged.push(match ?? { bucket: point.bucket, feedback_count: 0, rated_request_count: 0, weighted_score: null });
  }
  for (const item of rawFeedbackPoints) {
    if (!seen.has(item.bucket)) merged.push(item);
  }
  merged.sort((a, b) => Date.parse(a.bucket) - Date.parse(b.bucket));
  return merged;
}

export function formatFeedbackScore(score: number | null | undefined): string {
  if (score == null || !Number.isFinite(score)) return '—';
  const rounded = Number(score.toFixed(2));
  if (Object.is(rounded, -0) || rounded === 0) return '0';
  return rounded > 0 ? `+${rounded}` : `${rounded}`;
}

export function feedbackScoreTone(score: number | null | undefined): StatusTone {
  if (score == null || !Number.isFinite(score)) return 'neutral';
  if (score > 0) return 'success';
  if (score < 0) return 'danger';
  return 'neutral';
}

export function feedbackBucketTone(min: number, max: number): 'negative' | 'neutral' | 'positive' {
  if (max <= 0 && min < 0) return 'negative';
  if (min >= 0 && max > 0) return 'positive';
  return 'neutral';
}
