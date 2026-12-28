import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, createHeaders, type CursorPage } from '#lib/management/http.js';
import { PRICING_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { compactQuery } from '#lib/management/query.js';

export type PricingRevisionSummary = components['schemas']['PricingRevisionSummary'];
export type PricingRevision = components['schemas']['PricingRevisionResponse'];
export type PriceDraft = components['schemas']['PriceRequest'];

export async function listPricing(
  cursor?: string,
  signal?: AbortSignal,
  limit = PRICING_PAGE_SIZE
): Promise<CursorPage<PricingRevisionSummary>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/pricing/revisions', { params: { query: compactQuery({ cursor, limit }) }, signal })
  );
}

export async function getPricingRevision(id: string, signal?: AbortSignal): Promise<PricingRevision> {
  return unwrap(
    await apiClient.GET('/api/v1/pricing/revisions/{pricing_revision_id}', {
      params: { path: { pricing_revision_id: id } },
      signal
    })
  );
}

export async function createPricingRevision(
  effectiveAt: string,
  prices: PriceDraft[],
  requestId: string
): Promise<PricingRevision> {
  return unwrap(
    await apiClient.POST('/api/v1/pricing/revisions', {
      params: { header: createHeaders(requestId) },
      body: { effective_at: effectiveAt, prices }
    })
  );
}

const root = ['pricing'] as const;
const pages = () => [...root, 'page'] as const;

export const pricingKeys = {
  root,
  pages,
  page: (cursor?: string) => [...pages(), cursor ?? 'first'] as const,
  latest: () => [...root, 'latest'] as const,
  revision: (id: string) => [...root, 'revision', id] as const,
  sources: () => [...root, 'sources'] as const,
  sourceSnapshots: (sourceId: string) => [...root, 'source-snapshots', sourceId] as const,
  referenceCatalog: () => [...root, 'reference-catalog'] as const
};
