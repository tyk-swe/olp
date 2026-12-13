import { queryOptions } from '@tanstack/svelte-query';
import { listPublications, type PublicationKind } from './api.js';
import { publicationKeys } from './api.js';

export const publicationQueries = {
  list: (kind: PublicationKind) =>
    queryOptions({ queryKey: publicationKeys.list(kind), queryFn: ({ signal }) => listPublications(kind, signal) })
};
