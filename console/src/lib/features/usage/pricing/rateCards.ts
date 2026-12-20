import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, createHeaders, type CursorPage } from '#lib/management/http.js';
import { listPricingPage } from './discounts.js';

export type RateCard = components['schemas']['RateCard'];
export type RateCardRevision = components['schemas']['RateCardRevision'];
export type CardPriceDraft = components['schemas']['RateCardPriceEntry'];
export type RateCardOwnerKind = components['schemas']['RateCardOwner']['kind'];
export type RateCardRevisionInput = components['schemas']['RateCardRevisionRequest'];

const rateCards = ['rate-cards'] as const;
export const rateCardKeys = { all: rateCards, page: (cursor?: string) => [...rateCards, cursor ?? ''] as const };

export async function listRateCards(cursor?: string, signal?: AbortSignal): Promise<CursorPage<RateCard>> {
  return listPricingPage('/api/v1/rate-cards', cursor, signal);
}

export async function createRateCard(
  owner: { kind: RateCardOwnerKind; id?: string | null },
  requestId: string
): Promise<RateCard> {
  return unwrap(
    await apiClient.POST('/api/v1/rate-cards', { params: { header: createHeaders(requestId) }, body: { owner } })
  );
}

export async function createRateCardRevision(
  cardId: string,
  draft: RateCardRevisionInput,
  requestId: string
): Promise<RateCardRevision> {
  return unwrap(
    await apiClient.POST('/api/v1/rate-cards/{rate_card_id}/revisions', {
      params: { path: { rate_card_id: cardId }, header: createHeaders(requestId) },
      body: draft
    })
  );
}
