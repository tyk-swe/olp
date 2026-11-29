import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, createHeaders } from '#lib/management/http.js';
import type { CursorPage } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';

export type PricingDiscount = components['schemas']['Discount'];
export type DiscountInput = components['schemas']['DiscountRequest'];

export async function listDiscounts(
  cursor?: string
): Promise<CursorPage<PricingDiscount>> {
  const { data, error, response } = await apiClient.GET(
    '/api/v1/pricing/discounts',
    { params: { query: compactQuery({ cursor, limit: 25 }) } }
  );
  return unwrapPage({ data, error, response });
}

export async function createDiscount(
  input: DiscountInput,
  requestId: string
): Promise<PricingDiscount> {
  const { data, error, response } = await apiClient.POST(
    '/api/v1/pricing/discounts',
    {
      params: { header: createHeaders(requestId) },
      body: input
    }
  );
  return unwrap({ data, error, response });
}
