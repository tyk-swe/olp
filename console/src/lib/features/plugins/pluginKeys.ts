const root = ['plugins'] as const;

export const pluginKeys = {
  root,
  list: () => [...root, 'list'] as const,
  index: () => [...root, 'index'] as const
};
