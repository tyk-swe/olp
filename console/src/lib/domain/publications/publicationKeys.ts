import type { PublicationKind } from './api.js';

const root = ['agent-publications'] as const;

export const publicationKeys = {
  root,
  list: (kind: PublicationKind) => [...root, kind] as const
};
