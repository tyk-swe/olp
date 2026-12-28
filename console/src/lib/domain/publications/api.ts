import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrapPage, type CursorPage } from '#lib/management/http.js';
import { PICKER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectAll } from '#lib/management/pagination.js';
import { queryOptions } from '@tanstack/svelte-query';

export type PublicationKind = 'toolsets' | 'agents' | 'prompts';
export type PublicationSummary = components['schemas']['AgentPublicationSummary'];

export const publicationCollections = {
  toolsets: '/api/v1/toolsets',
  agents: '/api/v1/agents',
  prompts: '/api/v1/prompts'
} as const;

export const listPublications = (kind: PublicationKind, signal?: AbortSignal) =>
  collectAll((query) => apiClient.GET(publicationCollections[kind], { params: { query }, signal }));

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
  revisions: (kind: PublicationKind, id: string) => [...root, kind, id, 'revisions'] as const,
  revision: (kind: PublicationKind, id: string, revisionId: string) =>
    [...root, kind, id, 'revisions', revisionId] as const,
  metrics: (id: string, label: string, windowDays: string) =>
    [...root, 'prompts', id, 'metrics', label, windowDays] as const
};

export const publicationQueries = {
  list: (kind: PublicationKind) =>
    queryOptions({ queryKey: publicationKeys.list(kind), queryFn: ({ signal }) => listPublications(kind, signal) })
};
