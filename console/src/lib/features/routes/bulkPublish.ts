import { validRouteSlug } from '#lib/routeIdentity.js';
import type { BatchRouteConflictPolicy, CreateRouteDraftInput } from './api.js';

export type SlugFormat = 'model_id' | 'provider_prefix';

export interface BulkPublishCandidate {
  id: string;
  providerId: string;
  providerName: string;
  providerKind?: string;
  upstreamModel: string;
  displayName?: string;
  operations: string[];
  projectId?: string | null;
}

export interface BulkPublishEntry {
  id: string;
  slug: string;
}

export interface BulkPublishReceipt {
  created: string[];
  skipped: { slug: string; reason: string }[];
  generation?: number;
}

export const SLUG_FORMAT_OPTIONS = [
  { value: 'model_id', label: 'Model ID' },
  { value: 'provider_prefix', label: 'Provider prefix' }
] as const;

export const CONFLICT_POLICY_LABELS: Record<BatchRouteConflictPolicy, string> = {
  skip_existing: 'Skip existing slugs',
  fail: 'Fail entire batch'
};

export function slugifyProviderPrefix(providerName: string, fallback = ''): string {
  const sanitize = (value: string) =>
    value
      .trim()
      .toLowerCase()
      .replace(/[^a-z0-9._:@-]+/g, '-')
      .replace(/^[^a-z0-9]+/, '')
      .replace(/-+$/, '');
  return sanitize(providerName) || sanitize(fallback) || 'provider';
}

export function defaultSlugForModel(
  upstreamModel: string,
  format: SlugFormat,
  providerName: string,
  providerKind?: string
): string {
  const model = upstreamModel.trim();
  const candidate =
    format === 'provider_prefix' ? `${slugifyProviderPrefix(providerName, providerKind)}/${model}` : model;
  return validRouteSlug(candidate) ? candidate : '';
}

export function validateBulkSlugs(entries: readonly BulkPublishEntry[]): Record<string, string> {
  const errors: Record<string, string> = {};
  const counts = new Map<string, number>();

  for (const entry of entries) {
    const trimmed = entry.slug.trim();
    if (!trimmed) continue;
    counts.set(trimmed, (counts.get(trimmed) ?? 0) + 1);
  }

  for (const entry of entries) {
    const trimmed = entry.slug.trim();
    if (!trimmed) {
      errors[entry.id] = 'Enter a route slug.';
    } else if (!validRouteSlug(trimmed)) {
      errors[entry.id] = 'Enter a valid route slug.';
    } else if ((counts.get(trimmed) ?? 0) > 1) {
      errors[entry.id] = 'Duplicate slug in this batch.';
    }
  }

  return errors;
}

export function buildBatchRouteInput(
  candidate: BulkPublishCandidate,
  slug: string,
  projectId: string | null | undefined = candidate.projectId
): CreateRouteDraftInput {
  return {
    slug: slug.trim(),
    project_id: projectId ?? null,
    operations: candidate.operations,
    max_attempts: 2,
    overall_timeout_ms: 120000,
    targets: [
      {
        provider_id: candidate.providerId,
        provider_model: candidate.upstreamModel,
        priority: 1,
        weight: 100,
        timeout_ms: 60000
      }
    ]
  };
}

export function formatBulkPublishSummary(receipt: Pick<BulkPublishReceipt, 'created' | 'skipped'>): string {
  const createdCount = receipt.created.length;
  const skippedCount = receipt.skipped.length;
  if (createdCount === 0 && skippedCount > 0) {
    return `${skippedCount} existing ${skippedCount === 1 ? 'slug was' : 'slugs were'} skipped. No new routes were published.`;
  }
  const createdText = `${createdCount} ${createdCount === 1 ? 'route' : 'routes'} published`;
  if (skippedCount > 0) {
    return `${createdText} (${skippedCount} existing ${skippedCount === 1 ? 'slug' : 'slugs'} skipped).`;
  }
  return `${createdText}.`;
}
