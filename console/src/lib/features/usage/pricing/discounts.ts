import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, createHeaders, type CursorPage } from '#lib/management/http.js';
import { PRICING_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { compactQuery } from '#lib/management/query.js';

export type PricingDiscount = components['schemas']['Discount'];
export type DiscountInput = components['schemas']['DiscountRequest'];

type PricingPagePath = '/api/v1/pricing/discounts' | '/api/v1/pricing/revisions' | '/api/v1/rate-cards';
type PricingPageGet = (
  path: PricingPagePath,
  init: { params: { query: { cursor?: string; limit?: number } }; signal?: AbortSignal }
) => Promise<{ data?: { items: unknown[]; next_cursor?: string | null }; error?: unknown; response: Response }>;

export async function listPricingPage<T>(
  path: PricingPagePath,
  cursor?: string,
  signal?: AbortSignal
): Promise<CursorPage<T>> {
  return unwrapPage(
    await (apiClient.GET as PricingPageGet)(path, {
      params: { query: compactQuery({ cursor, limit: PRICING_PAGE_SIZE }) },
      signal
    })
  ) as CursorPage<T>;
}

export async function listDiscounts(cursor?: string, signal?: AbortSignal): Promise<CursorPage<PricingDiscount>> {
  return listPricingPage('/api/v1/pricing/discounts', cursor, signal);
}

export async function createDiscount(input: DiscountInput, requestId: string): Promise<PricingDiscount> {
  return unwrap(
    await apiClient.POST('/api/v1/pricing/discounts', { params: { header: createHeaders(requestId) }, body: input })
  );
}

const discounts = ['pricing-discounts'] as const;

export const discountKeys = { all: discounts, page: (cursor?: string) => [...discounts, cursor ?? ''] as const };
