import { publicationKeys } from '#lib/domain/publications/publicationKeys.js';

const servers = [...publicationKeys.root, 'servers'] as const;

export const agentKeys = {
  server: (id: string) => [...servers, id] as const,
  call: (id: string) => ['mcp-tool-call', id] as const,
  grants: () => ['mcp-grants'] as const,
  mcpExecutables: () => ['mcp-executables'] as const,
  servers: () => servers,
  delegationOptions: (keyID: string) =>
    ['agent-delegation-options', keyID] as const,
  runs: (project: string, cursor?: string) =>
    ['agent-runs', project, cursor ?? ''] as const,
  run: (runID: string) => ['agent-run', runID] as const,
  runSpans: (runID: string, cursor?: string, spanID?: string) =>
    ['agent-run-spans', runID, cursor ?? '', spanID ?? ''] as const,
  investigations: (project: string, cursor?: string) =>
    ['investigations', project, cursor ?? ''] as const,
  investigation: (id: string) => ['investigation', id] as const,
  tasks: (project: string, cursor?: string) =>
    ['a2a-tasks', project, cursor ?? ''] as const,
  task: (taskID: string) => ['a2a-task', taskID] as const,
  delegations: (project: string, cursor?: string, delegationID?: string) =>
    ['agent-delegations', project, cursor ?? '', delegationID ?? ''] as const,
  allToolCalls: ['mcp-tool-calls'] as const,
  toolCalls: (project: string, key: string, cursor?: string) =>
    ['mcp-tool-calls', project, key, cursor ?? ''] as const,
  allExposures: ['execution-debits'] as const,
  exposures: (key: string, cursor?: string) =>
    ['execution-debits', key, cursor ?? ''] as const
};
