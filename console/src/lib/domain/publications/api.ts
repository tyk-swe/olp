import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrapPage, type CursorPage } from '#lib/management/http.js';
import { PICKER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectAll } from '#lib/management/pagination.js';
import { queryOptions } from '@tanstack/svelte-query';

export type PublicationKind = 'toolsets' | 'agents' | 'prompts';
export type PublicationSummary = components['schemas']['AgentPublicationSummary'];
export type PromptCollection = components['schemas']['PromptCollection'];
export type PromptShare = components['schemas']['PromptShare'];
export type PromptScope = 'all' | 'owned' | 'shared';
export type PromptListFilter = { collectionId?: string; scope?: PromptScope };

export const publicationCollections = {
  toolsets: '/api/v1/toolsets',
  agents: '/api/v1/agents',
  prompts: '/api/v1/prompts'
} as const;

export const listPublications = (kind: PublicationKind, signal?: AbortSignal) =>
  collectAll((query) => apiClient.GET(publicationCollections[kind], { params: { query }, signal }));

export const listPrompts = (filter: PromptListFilter = {}, signal?: AbortSignal) =>
  collectAll((query) =>
    apiClient.GET('/api/v1/prompts', {
      params: {
        query: {
          ...query,
          ...(filter.collectionId ? { collection_id: filter.collectionId } : {}),
          ...(filter.scope && filter.scope !== 'all' ? { scope: filter.scope } : {})
        }
      },
      signal
    })
  );

export const listPromptCollections = (projectId?: string, signal?: AbortSignal) =>
  collectAll((query) =>
    apiClient.GET('/api/v1/prompt-collections', {
      params: { query: { ...query, ...(projectId ? { project_id: projectId } : {}) } },
      signal
    })
  );

export const listPromptShares = (publicationId: string, signal?: AbortSignal) =>
  collectAll((query) =>
    apiClient.GET('/api/v1/prompts/{publication_id}/shares', {
      params: { path: { publication_id: publicationId }, query },
      signal
    })
  );

export async function listPublicationPage(
  kind: PublicationKind,
  cursor?: string,
  signal?: AbortSignal,
  limit = PICKER_PAGE_SIZE
): Promise<CursorPage<PublicationSummary>> {
  return unwrapPage(
    await apiClient.GET(publicationCollections[kind], { params: { query: { limit, cursor } }, signal })
  );
}

const root = ['agent-publications'] as const;

export const publicationKeys = {
  root,
  list: (kind: PublicationKind) => [...root, kind] as const,
  prompts: (filter: PromptListFilter = {}) =>
    [...root, 'prompts', filter.scope ?? 'all', filter.collectionId ?? ''] as const,
  collections: (projectId = '') => [...root, 'prompt-collections', projectId] as const,
  shares: (publicationId: string) => [...root, 'prompts', publicationId, 'shares'] as const,
  revisions: (kind: PublicationKind, id: string) => [...root, kind, id, 'revisions'] as const,
  revision: (kind: PublicationKind, id: string, revisionId: string) =>
    [...root, kind, id, 'revisions', revisionId] as const
};

export const publicationQueries = {
  list: (kind: PublicationKind) =>
    queryOptions({ queryKey: publicationKeys.list(kind), queryFn: ({ signal }) => listPublications(kind, signal) }),
  prompts: (filter: PromptListFilter = {}) =>
    queryOptions({ queryKey: publicationKeys.prompts(filter), queryFn: ({ signal }) => listPrompts(filter, signal) }),
  collections: (projectId?: string) =>
    queryOptions({
      queryKey: publicationKeys.collections(projectId ?? ''),
      queryFn: ({ signal }) => listPromptCollections(projectId, signal)
    })
};
