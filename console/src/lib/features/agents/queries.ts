import { queryOptions } from '@tanstack/svelte-query';
import {
  getInvestigation,
  getRun,
  getTask,
  listDelegations,
  listInvestigations,
  listRuns,
  listRunSpans,
  listTasks
} from './api.js';
import { agentKeys } from './agentKeys.js';

const liveQuery = {
  staleTime: 0,
  gcTime: 0,
  retry: false
} as const;

export const agentQueries = {
  delegations: (project: string, cursor?: string, delegationID?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.delegations(project, cursor, delegationID),
      queryFn: () => listDelegations(project, cursor, delegationID)
    }),
  investigation: (investigationID: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.investigation(investigationID),
      queryFn: () => getInvestigation(investigationID)
    }),
  investigations: (projectID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.investigations(projectID, cursor),
      queryFn: () => listInvestigations(projectID, cursor)
    }),
  run: (runID: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.run(runID),
      queryFn: () => getRun(runID)
    }),
  runSpans: (runID: string, cursor?: string, spanID?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.runSpans(runID, cursor, spanID),
      queryFn: () => listRunSpans(runID, cursor, spanID)
    }),
  runs: (projectID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.runs(projectID, cursor),
      queryFn: () => listRuns(projectID, cursor)
    }),
  task: (taskID: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.task(taskID),
      queryFn: () => getTask(taskID)
    }),
  tasks: (projectID: string, cursor?: string) =>
    queryOptions({
      ...liveQuery,
      queryKey: agentKeys.tasks(projectID, cursor),
      queryFn: () => listTasks(projectID, cursor)
    })
};
