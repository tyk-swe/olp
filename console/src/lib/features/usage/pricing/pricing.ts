import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, createHeaders, type CursorPage } from '#lib/management/http.js';
import { listPricingPage } from './discounts.js';

export type PricingRevision = components['schemas']['PricingRevisionResponse'];
export type PriceDraft = components['schemas']['PriceRequest'];

export async function listPricing(cursor?: string, signal?: AbortSignal): Promise<CursorPage<PricingRevision>> {
  return listPricingPage('/api/v1/pricing/revisions', cursor, signal);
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
  sourceSnapshots: (sourceId: string) => [...root, 'source-snapshots', sourceId] as const,
  referenceCatalog: () => [...root, 'reference-catalog'] as const
};
