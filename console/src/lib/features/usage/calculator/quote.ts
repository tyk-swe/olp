import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap } from '#lib/management/http.js';

export type PricingQuoteRequest = components['schemas']['PricingQuoteRequest'];
export type PricingQuote = components['schemas']['PricingQuoteResponse'];

/** Prices one attempt's usage exactly as accounting would record it. */
export async function quoteUsage(body: PricingQuoteRequest, signal?: AbortSignal): Promise<PricingQuote> {
  return unwrap(await apiClient.POST('/api/v1/pricing/quote', { body, signal }));
}
