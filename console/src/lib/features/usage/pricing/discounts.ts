import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, createHeaders, type CursorPage } from '#lib/management/http.js';
import { PRICING_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { compactQuery } from '#lib/management/query.js';

export type PricingDiscount = components['schemas']['Discount'];
export type DiscountInput = components['schemas']['DiscountRequest'];

export async function listDiscounts(cursor?: string, signal?: AbortSignal): Promise<CursorPage<PricingDiscount>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/pricing/discounts', {
      params: { query: compactQuery({ cursor, limit: PRICING_PAGE_SIZE }) },
      signal
    })
  );
}

export async function createDiscount(input: DiscountInput, requestId: string): Promise<PricingDiscount> {
  return unwrap(
    await apiClient.POST('/api/v1/pricing/discounts', { params: { header: createHeaders(requestId) }, body: input })
  );
}

const discounts = ['pricing-discounts'] as const;
const rateCards = ['rate-cards'] as const;

export const discountKeys = { all: discounts, page: (cursor?: string) => [...discounts, cursor ?? ''] as const };
export const rateCardKeys = { all: rateCards, page: (cursor?: string) => [...rateCards, cursor ?? ''] as const };
