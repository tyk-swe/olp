const root = ['api-keys'] as const;

export const apiKeyKeys = {
  root,
  list: () => [...root, 'list'] as const,
  detail: (id: string) => [...root, 'detail', id] as const,
  page: (cursor?: string, createdBy?: string) =>
    [...root, 'page', createdBy ?? 'all', cursor ?? 'first'] as const,
  pauseRollout: (id: string) => [...root, 'pause-rollout', id] as const
};
