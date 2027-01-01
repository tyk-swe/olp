import { projectKeys } from '#lib/domain/projects/api.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, ifMatch } from '#lib/management/http.js';
import type { components } from '#lib/management/schema.js';
export type AggregateBudget = components['schemas']['AggregateBudget'];
export type BudgetPolicy = components['schemas']['BudgetPolicy'];
export type ResetBudgetSpendResponse = components['schemas']['ResetBudgetSpendResponse'];
export async function getBudget(
  projectId?: string,
  signal?: AbortSignal,
  organizationId?: string
): Promise<AggregateBudget> {
  if (organizationId)
    return unwrap(
      await apiClient.GET('/api/v1/organizations/{organization_id}/budget', {
        params: { path: { organization_id: organizationId } },
        signal
      })
    );
  return projectId
    ? unwrap(
        await apiClient.GET('/api/v1/projects/{project_id}/budget', {
          params: { path: { project_id: projectId } },
          signal
        })
      )
    : unwrap(await apiClient.GET('/api/v1/budgets/installation', { signal }));
}
export async function putBudget(
  projectId: string | undefined,
  etag: string,
  policy: BudgetPolicy | null,
  organizationId?: string
): Promise<AggregateBudget> {
  const headers = ifMatch(etag);
  if (organizationId)
    return unwrap(
      await apiClient.PUT('/api/v1/organizations/{organization_id}/budget', {
        params: { path: { organization_id: organizationId }, header: headers },
        body: { policy }
      })
    );
  return projectId
    ? unwrap(
        await apiClient.PUT('/api/v1/projects/{project_id}/budget', {
          params: { path: { project_id: projectId }, header: headers },
          body: { policy }
        })
      )
    : unwrap(await apiClient.PUT('/api/v1/budgets/installation', { params: { header: headers }, body: { policy } }));
}
export async function resetBudget(
  projectId: string | undefined,
  etag: string,
  organizationId?: string
): Promise<ResetBudgetSpendResponse> {
  const headers = ifMatch(etag);
  if (organizationId)
    return unwrap(
      await apiClient.POST('/api/v1/organizations/{organization_id}/budget/reset-spend', {
        params: { path: { organization_id: organizationId }, header: headers }
      })
    );
  return projectId
    ? unwrap(
        await apiClient.POST('/api/v1/projects/{project_id}/budget/reset-spend', {
          params: { path: { project_id: projectId }, header: headers }
        })
      )
    : unwrap(await apiClient.POST('/api/v1/budgets/installation/reset-spend', { params: { header: headers } }));
}

const root = [...projectKeys.root, 'aggregate-budget'] as const;

export const aggregateBudgetKeys = { root, detail: (scopeId: string) => [...root, scopeId] as const };
