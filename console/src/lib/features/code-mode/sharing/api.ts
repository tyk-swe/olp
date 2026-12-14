import { queryOptions } from '@tanstack/svelte-query';
import { createHeaders, unwrap } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { validated } from '#lib/editing/validation.js';
import { codeKeys, type CodeAccount, type CodePool } from '../api.js';

export type Share = components['schemas']['CodePluginShare'];
export type Offer = components['schemas']['CodePluginOffer'];

export function listShares(project_id: string, signal: AbortSignal) {
  return collectAll((query) =>
    apiClient.GET('/api/v1/code/plugin-shares', { params: { query: { ...query, project_id } }, signal })
  );
}

export async function offerShare(body: Offer, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/plugin-shares', { params: { header: createHeaders(requestId) }, body })
  );
}

export type Decision = { id: string; kind: 'approve' | 'revoke' };

export async function decideShare({ id, kind }: Decision, requestId: string) {
  return unwrap(
    await apiClient.POST(`/api/v1/code/plugin-shares/{id}/${kind}`, {
      params: { path: { id }, header: createHeaders(requestId) }
    })
  );
}

export function sharesQuery(principal: string, projectId: string) {
  return queryOptions({
    queryKey: [...codeKeys.root, 'shares', principal, projectId],
    queryFn: ({ signal }) => listShares(projectId, signal),
    staleTime: 0
  });
}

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
