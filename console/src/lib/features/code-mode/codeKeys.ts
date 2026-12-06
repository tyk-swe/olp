import type {
  CodeClientSelection,
  CodeFilters
} from '#lib/features/code-mode/api.js';

const root = ['code-mode'] as const;
export const codeKeys = {
  root,
  collection: (name: string, filters: CodeFilters) =>
    [...root, name, filters] as const,
  allAccounts: (projectId: string) =>
    [...root, 'accounts', 'all', projectId] as const,
  allPools: (projectId: string) =>
    [...root, 'pools', 'all', projectId] as const,
  allRoutes: (projectId: string) =>
    [...root, 'routes', 'all', projectId] as const,
  attemptDecisions: (projectId: string, attemptIds: readonly string[]) =>
    [...root, 'decisions', { project_id: projectId }, attemptIds] as const,
  inventory: (project: string, kind: string) =>
    [...root, 'inventory', project, kind] as const,
  revisions: (id: string, cursor?: string) =>
    [...root, 'revisions', id, cursor ?? ''] as const,
  configuration: (
    id: string,
    revision: string,
    gatewayURL: string,
    selection: CodeClientSelection
  ) => [...root, 'configuration', id, revision, gatewayURL, selection] as const
};
