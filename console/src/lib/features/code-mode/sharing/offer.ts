import { validated } from '#lib/editing/validation.js';
import type { CodeAccount, CodePool } from '../api.js';
import type { Offer } from './api.js';

export const disclosure =
  'The computer owner can see all prompts, code, tool results and replies sent through this account. The provider charges the account owner for usage.';

export const emptyOffer = (): Offer => ({ runner_id: '', pool_id: '', models: [] });

export function validateOffer(draft: Offer, account: CodeAccount | undefined, pools: readonly CodePool[]) {
  return validated(
    {
      runner_id: account ? undefined : 'Choose an activated paired account.',
      pool_id: pools.some((pool) => pool.id === draft.pool_id) ? undefined : 'Choose an available shared pool.',
      models:
        draft.models.length && draft.models.every((model) => account?.models.includes(model))
          ? undefined
          : 'Select at least one model available on this account.'
    },
    () => draft
  );
}
