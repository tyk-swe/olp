const root = ['plugins'] as const;
export const pluginKeys = {
  root,
  stage: (id: string) => [...root, 'stage', id] as const,
  list: [...root, 'list'] as const,
  index: [...root, 'index'] as const,
  builds: [...root, 'builds'] as const,
  runtime: [...root, 'runtime'] as const,
  registry: [...root, 'registry'] as const
};
