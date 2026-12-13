const root = ['overview'] as const;

export const overviewKeys = {
  root,
  summary: () => [...root, 'summary'] as const,
  traffic: () => [...root, 'traffic'] as const
};
