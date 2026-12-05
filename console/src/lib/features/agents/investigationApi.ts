import { apiClient } from '#lib/session/client.js';
import type { components } from '#lib/management/schema.js';
import { unwrap, unwrapPage, createHeaders } from '#lib/management/http.js';
import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';

export type InvestigationWrite = components['schemas']['InvestigationWrite'];
export type InvestigationEvidence =
  components['schemas']['InvestigationEvidence'];

export const listInvestigations = async (
  project?: string,
  cursor?: string,
  signal?: AbortSignal
) =>
  unwrapPage(
    await apiClient.GET('/api/v1/investigations', {
      params: {
        query: {
          project_id: project || undefined,
          cursor,
          limit: DEFAULT_PAGE_SIZE
        }
      },
      signal
    })
  );

export const getInvestigation = async (id: string, signal?: AbortSignal) =>
  unwrap(
    await apiClient.GET('/api/v1/investigations/{investigation_id}', {
      params: { path: { investigation_id: id } },
      signal
    })
  );

export const createInvestigation = async (
  input: InvestigationWrite,
  requestId: string
) =>
  unwrap(
    await apiClient.POST('/api/v1/investigations', {
      params: { header: createHeaders(requestId) },
      body: input
    })
  );
