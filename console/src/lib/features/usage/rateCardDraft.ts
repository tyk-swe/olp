import { INCOMPLETE_DATE_TIME } from '#lib/editing/dateInput.js';
import { validated, type Validation } from '#lib/editing/validation.js';
import {
  emptyPriceFields,
  priceEntryFields,
  type PriceFieldValues
} from './priceEntry';
import { parseEffectiveIso } from './pricingValidation';
import type {
  CardPriceDraft,
  RateCardOwnerKind,
  RateCardRevisionInput
} from './rateCards';

export type PriceEntryRow = PriceFieldValues & {
  providerKind: string;
  vendorId: string;
  model: string;
  operation: string;
};

export function emptyPriceRow(providerKind: string): PriceEntryRow {
  return {
    providerKind,
    vendorId: '',
    model: '',
    operation: 'generation',
    ...emptyPriceFields()
  };
}

export type RateCardOwnerDraft = {
  kind: RateCardOwnerKind;
  organization: string;
  project: string;
};

export type RateCardOwnerField = keyof RateCardOwnerDraft;

export type RateCardRevisionDraft = {
  markup: string;
  effectiveAt: string;
  rows: PriceEntryRow[];
};

export type RateCardRevisionField =
  'markup' | 'effectiveAt' | `model-${number}`;

export function emptyRateCardRevisionDraft(): RateCardRevisionDraft {
  return { markup: '', effectiveAt: '', rows: [] };
}

export const rateCardRevisionServerFields: Readonly<
  Record<string, RateCardRevisionField>
> = { markup: 'markup', effective_at: 'effectiveAt' };

export function rateCardOwnerServerFields(
  kind: RateCardOwnerKind
): Readonly<Record<string, RateCardOwnerField>> {
  return kind === 'installation'
    ? { 'owner.kind': 'kind' }
    : { 'owner.kind': 'kind', 'owner.id': kind };
}

export function validateRateCardOwner(
  draft: RateCardOwnerDraft
): Validation<{ kind: RateCardOwnerKind; id?: string }, RateCardOwnerField> {
  const { kind } = draft;
  if (kind === 'installation') return { ok: true, value: { kind } };
  const id = draft[kind];
  return validated(
    { [kind]: id ? undefined : `Choose the ${kind} this card belongs to.` },
    () => ({ kind, id })
  );
}

function cardPriceDraft(
  row: PriceEntryRow
): Validation<CardPriceDraft | null, never> {
  if (!row.providerKind || !row.model.trim()) return { ok: true, value: null };
  const fields = priceEntryFields(row);
  if (!fields.ok) return fields;
  return {
    ok: true,
    value: {
      provider_kind: row.providerKind as CardPriceDraft['provider_kind'],
      vendor_id: row.vendorId || null,
      model: row.model.trim(),
      operation: row.operation as CardPriceDraft['operation'],
      ...fields.value
    }
  };
}

function prepareRateCardRevision(
  markup: string,
  effectiveAt: string,
  rows: readonly PriceEntryRow[]
): Validation<RateCardRevisionInput, never> {
  const prices: CardPriceDraft[] = [];
  for (const row of rows) {
    const draft = cardPriceDraft(row);
    if (!draft.ok) return draft;
    if (draft.value !== null) prices.push(draft.value);
  }
  const effectiveIso = effectiveAt
    ? parseEffectiveIso(effectiveAt)
    : { ok: true as const, value: undefined };
  if (!effectiveIso.ok) return effectiveIso;
  return {
    ok: true,
    value: {
      effective_at: effectiveIso.value,
      markup: markup.trim(),
      prices: prices.length ? prices : undefined
    }
  };
}

export function validateRateCardRevision(
  { markup, effectiveAt, rows }: RateCardRevisionDraft,
  incompleteDate: boolean
): Validation<RateCardRevisionInput, RateCardRevisionField> {
  const checked = validated<
    ReturnType<typeof prepareRateCardRevision>,
    RateCardRevisionField
  >(
    {
      markup: markup.trim() ? undefined : 'A revision needs a markup.',
      effectiveAt: incompleteDate ? INCOMPLETE_DATE_TIME : undefined,
      ...Object.fromEntries(
        rows.map(({ model }, index) => [
          `model-${index}`,
          model.trim() ? undefined : 'Enter a model.'
        ])
      )
    },
    () => prepareRateCardRevision(markup, effectiveAt, rows)
  );
  if (!checked.ok) return checked;
  return checked.value;
}
