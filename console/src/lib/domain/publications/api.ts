import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrapPage } from '#lib/management/http.js';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';

export type PublicationKind = 'toolsets' | 'agents' | 'prompts';
export type PublicationSummary =
  components['schemas']['AgentPublicationSummary'];

export const publicationCollections = {
  toolsets: '/api/v1/toolsets',
  agents: '/api/v1/agents',
  prompts: '/api/v1/prompts'
} as const;

export const listPublications = (kind: PublicationKind, signal?: AbortSignal) =>
  collectCursorPages(async (cursor) =>
    unwrapPage(
      await apiClient.GET(publicationCollections[kind], {
        params: { query: { cursor, limit: COLLECTION_PAGE_SIZE } },
        signal
      })
    )
  );
