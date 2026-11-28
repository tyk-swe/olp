import { INCOMPLETE_DATE_TIME } from '#lib/editing/dateInput.js';
import {
  formProblem,
  validated,
  type Validation
} from '#lib/editing/validation.js';
import { errorMessage } from '#lib/management/http.js';
import { prepareRateCardRevision, type PriceEntryRow } from './priceEntry';
import type { RateCardOwnerKind, RateCardRevisionInput } from './rateCards';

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
  const prepared = checked.value;
  return prepared.ok
    ? { ok: true, value: prepared.value }
    : formProblem(errorMessage(prepared.error));
}
