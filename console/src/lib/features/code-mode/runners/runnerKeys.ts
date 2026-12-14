import { queryOptions } from '@tanstack/svelte-query';
import { codeKeys } from '../api.js';
import { listRunners } from './api.js';

export function runnerQuery(projectId: string, ownerId: string) {
  return queryOptions({
    queryKey: [...codeKeys.root, 'runners', projectId, ownerId],
    queryFn: ({ signal }) => listRunners(projectId, signal),
    staleTime: 0
  });
}

export function ownedPairedQuery(projectId: string, ownerId: string, enabled: boolean) {
  return queryOptions({
    ...runnerQuery(projectId, ownerId),
    enabled: enabled && !!ownerId,
    select: (runners) =>
      new Set(
        runners
          .filter(
            (runner) =>
              runner.project_id === projectId &&
              runner.owner_id === ownerId &&
              runner.placement === 'paired' &&
              !runner.revoked_at
          )
          .map((runner) => runner.id)
      )
  });
}
