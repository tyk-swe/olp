import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, createHeaders } from '#lib/management/http.js';
import type { CursorPage } from '#lib/management/http.js';
import { PRICING_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { compactQuery } from '#lib/management/query.js';

export type PricingRevision = components['schemas']['PricingRevisionResponse'];
export type PriceDraft = components['schemas']['PriceRequest'];

export async function listPricing(
  cursor?: string,
  signal?: AbortSignal
): Promise<CursorPage<PricingRevision>> {
  const { data, error, response } = await apiClient.GET(
    '/api/v1/pricing/revisions',
    {
      params: { query: compactQuery({ cursor, limit: PRICING_PAGE_SIZE }) },
      signal
    }
  );
  return unwrapPage({ data, error, response });
}

export async function createPricingRevision(
  effectiveAt: string,
  prices: PriceDraft[],
  requestId: string
): Promise<PricingRevision> {
  const { data, error, response } = await apiClient.POST(
    '/api/v1/pricing/revisions',
    {
      params: { header: createHeaders(requestId) },
      body: { effective_at: effectiveAt, prices }
    }
  );
  return unwrap({ data, error, response });
}
