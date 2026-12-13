import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, createHeaders, type CursorPage } from '#lib/management/http.js';
import { PRICING_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { compactQuery } from '#lib/management/query.js';

export type PricingRevision = components['schemas']['PricingRevisionResponse'];
export type PriceDraft = components['schemas']['PriceRequest'];

export async function listPricing(cursor?: string, signal?: AbortSignal): Promise<CursorPage<PricingRevision>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/pricing/revisions', {
      params: { query: compactQuery({ cursor, limit: PRICING_PAGE_SIZE }) },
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
  sources: () => [...root, 'sources'] as const,
  referenceCatalog: () => [...root, 'reference-catalog'] as const
};
