import {
  publicationCollections,
  type PublicationKind
} from '#lib/domain/publications/api.js';
import { apiClient } from '#lib/session/client.js';
import type { components } from '#lib/management/schema.js';
import {
  ApiProblem,
  ensureOk,
  unwrap,
  unwrapPage,
  createHeaders,
  mutationHeaders
} from '#lib/management/http.js';
import { collectCursorPages } from '#lib/management/pagination.js';
import type { PublicationCommand, PublicationIdentity } from './form';

export type Publication = components['schemas']['AgentPublication'];
export type Draft = components['schemas']['AgentPublicationWrite'];
export type ToolPin = components['schemas']['AgentToolPin'];
export type MCPServer = components['schemas']['MCPServerResponse'];
export type MCPCatalogPreview =
  components['schemas']['MCPCatalogPreviewResponse'];
export type MCPServerUpdate = components['schemas']['UpdateMCPServerRequest'];
export type Revision = components['schemas']['AgentPublicationRevision'];
export type PublicationLabel = NonNullable<Revision['labels']>[number];
export type Exposure = components['schemas']['ExecutionDebit'];
export type ToolCall = components['schemas']['MCPToolCallResponse'];
export type DelegationConsentRequest =
  components['schemas']['DelegationConsentRequest'];
export type DelegationConsent = components['schemas']['DelegationConsent'];

export async function getDelegationOptions(
  keyID: string,
  signal?: AbortSignal
) {
  return unwrap(
    await apiClient.GET('/api/v1/delegation-options', {
      params: { query: { api_key_id: keyID } },
      signal
    })
  );
}

export async function createDelegationConsent(
  input: DelegationConsentRequest
): Promise<DelegationConsent> {
  return unwrap(
    await apiClient.POST('/api/v1/delegation-consents', { body: input })
  );
}

const details = {
  toolsets: '/api/v1/toolsets/{publication_id}',
  agents: '/api/v1/agents/{publication_id}',
  prompts: '/api/v1/prompts/{publication_id}'
} as const;
const publications = {
  toolsets: '/api/v1/toolsets/{publication_id}/publish',
  agents: '/api/v1/agents/{publication_id}/publish',
  prompts: '/api/v1/prompts/{publication_id}/publish'
} as const;
const revisions = {
  toolsets: '/api/v1/toolsets/{publication_id}/revisions/{revision_id}',
  agents: '/api/v1/agents/{publication_id}/revisions/{revision_id}',
  prompts: '/api/v1/prompts/{publication_id}/revisions/{revision_id}'
} as const;

export const getPublication = async (kind: PublicationKind, id: string) =>
  unwrap(
    await apiClient.GET(details[kind], {
      params: { path: { publication_id: id } }
    })
  );
export const getRevision = async (
  kind: PublicationKind,
  id: string,
  revision: string
) =>
  unwrap(
    await apiClient.GET(revisions[kind], {
      params: { path: { publication_id: id, revision_id: revision } }
    })
  );
export const listServers = () =>
  collectCursorPages(async (cursor) =>
    unwrapPage(
      await apiClient.GET('/api/v1/mcp-servers', {
        params: { query: { cursor, limit: 200 } }
      })
    )
  );
export const getServer = async (id: string) =>
  unwrap(
    await apiClient.GET('/api/v1/mcp-servers/{server_id}', {
      params: { path: { server_id: id } }
    })
  );
export async function saveServer(
  current: MCPServer,
  input: MCPServerUpdate,
  requestId: string
) {
  return unwrap(
    await apiClient.PUT('/api/v1/mcp-servers/{server_id}', {
      params: {
        path: { server_id: current.id },
        header: mutationHeaders(current.etag, requestId)
      },
      body: input
    })
  );
}
export const listRuns = async (project?: string, cursor?: string) =>
  unwrapPage(
    await apiClient.GET('/api/v1/agent-runs', {
      params: { query: { project_id: project || undefined, cursor, limit: 50 } }
    })
  );

export const getRun = async (runID: string) =>
  unwrap(
    await apiClient.GET('/api/v1/agent-runs/{run_id}', {
      params: { path: { run_id: runID } }
    })
  );

export const listTasks = async (project?: string, cursor?: string) =>
  unwrapPage(
    await apiClient.GET('/api/v1/a2a-tasks', {
      params: { query: { project_id: project || undefined, cursor, limit: 50 } }
    })
  );

export const getTask = async (taskID: string) =>
  unwrap(
    await apiClient.GET('/api/v1/a2a-tasks/{task_id}', {
      params: { path: { task_id: taskID } }
    })
  );

export const listDelegations = async (
  project?: string,
  cursor?: string,
  delegationID?: string
) =>
  unwrapPage(
    await apiClient.GET('/api/v1/agent-delegations', {
      params: {
        query: {
          project_id: project || undefined,
          delegation_id: delegationID || undefined,
          cursor,
          limit: 50
        }
      }
    })
  );

export const listRunSpans = async (
  runID: string,
  cursor?: string,
  spanID?: string
) =>
  unwrapPage(
    await apiClient.GET('/api/v1/agent-runs/{run_id}/spans', {
      params: {
        path: { run_id: runID },
        query: { cursor, limit: 50, span_id: spanID }
      }
    })
  );

export type InvestigationWrite = components['schemas']['InvestigationWrite'];
export type InvestigationEvidence =
  components['schemas']['InvestigationEvidence'];

export const listInvestigations = async (project?: string, cursor?: string) =>
  unwrapPage(
    await apiClient.GET('/api/v1/investigations', {
      params: { query: { project_id: project || undefined, cursor, limit: 50 } }
    })
  );

export const getInvestigation = async (id: string) =>
  unwrap(
    await apiClient.GET('/api/v1/investigations/{investigation_id}', {
      params: { path: { investigation_id: id } }
    })
  );

export const createInvestigation = async (
  input: InvestigationWrite,
  requestId: string
) =>
  unwrap(
    await apiClient.POST('/api/v1/investigations', {
      params: { header: createHeaders(requestId) },
      body: input
    })
  );

export const listExposures = async (key?: string, cursor?: string) =>
  unwrapPage(
    await apiClient.GET('/api/v1/execution-debits', {
      params: { query: { api_key_id: key || undefined, cursor, limit: 50 } }
    })
  );

export const listToolCalls = async (
  project?: string,
  key?: string,
  cursor?: string
) =>
  unwrapPage(
    await apiClient.GET('/api/v1/mcp-tool-calls', {
      params: {
        query: {
          project_id: project || undefined,
          api_key_id: key || undefined,
          cursor,
          limit: 50
        }
      }
    })
  );

export async function savePublication(
  kind: PublicationKind,
  current: PublicationIdentity | null,
  input: Draft,
  requestId: string
) {
  return current
    ? unwrap(
        await apiClient.PUT(details[kind], {
          params: {
            path: { publication_id: current.id },
            header: mutationHeaders(current.etag, requestId)
          },
          body: input
        })
      )
    : unwrap(
        await apiClient.POST(publicationCollections[kind], {
          params: { header: createHeaders(requestId) },
          body: input
        })
      );
}
export async function publish(
  kind: PublicationKind,
  current: PublicationIdentity,
  requestId: string
) {
  return unwrap(
    await apiClient.POST(publications[kind], {
      params: {
        path: { publication_id: current.id },
        header: mutationHeaders(current.etag, requestId)
      }
    })
  );
}
export async function retire(
  kind: PublicationKind,
  current: PublicationIdentity,
  requestId: string
) {
  ensureOk(
    await apiClient.DELETE(details[kind], {
      params: {
        path: { publication_id: current.id },
        header: mutationHeaders(current.etag, requestId)
      }
    })
  );
}
export async function setLabel(
  current: PublicationIdentity,
  label: PublicationLabel,
  revision: string,
  requestId: string
) {
  return unwrap(
    await apiClient.PUT('/api/v1/prompts/{publication_id}/labels/{label}', {
      params: {
        path: { publication_id: current.id, label },
        header: mutationHeaders(current.etag, requestId)
      },
      body: { revision_id: revision }
    })
  );
}

export type PublicationReceipt =
  | { kind: 'updated'; publication: Publication; notice: string }
  | { kind: 'retired'; id: string; notice: string };

export async function executePublication(
  command: PublicationCommand,
  requestId: string
): Promise<PublicationReceipt> {
  switch (command.action) {
    case 'create':
    case 'update':
      return {
        kind: 'updated',
        publication: await savePublication(
          command.kind,
          command.action === 'create' ? null : command.observed,
          command.input,
          requestId
        ),
        notice: 'Draft saved. Publication is a separate action.'
      };
    case 'publish':
      return {
        kind: 'updated',
        publication: await publish(command.kind, command.observed, requestId),
        notice: 'Publication configuration updated.'
      };
    case 'retire':
      await retire(command.kind, command.observed, requestId);
      return {
        kind: 'retired',
        id: command.observed.id,
        notice: 'Publication configuration updated.'
      };
    case 'label':
      return {
        kind: 'updated',
        publication: await setLabel(
          command.observed,
          command.label,
          command.revision,
          requestId
        ),
        notice: 'Publication configuration updated.'
      };
  }
}

export const createServer = async (
  body: components['schemas']['CreateMCPServerRequest'],
  requestId: string
) =>
  unwrap(
    await apiClient.POST('/api/v1/mcp-servers', {
      body,
      params: { header: createHeaders(requestId) }
    })
  );
export const previewServerCatalog = async (id: string) =>
  unwrap(
    await apiClient.POST('/api/v1/mcp-servers/{server_id}/catalog-preview', {
      params: { path: { server_id: id } }
    })
  );
export async function approveServerCatalog(
  review: Pick<
    MCPCatalogPreview,
    'server_id' | 'etag' | 'discovered_protocol_version' | 'discovered_digest'
  >,
  requestId: string
) {
  return unwrap(
    await apiClient.POST('/api/v1/mcp-servers/{server_id}/catalog-approval', {
      params: {
        path: { server_id: review.server_id },
        header: mutationHeaders(review.etag, requestId)
      },
      body: {
        protocol_version: review.discovered_protocol_version,
        digest: review.discovered_digest
      }
    })
  );
}
export const retireServer = async (
  server: Pick<MCPServer, 'id' | 'etag'>,
  requestId: string
) =>
  ensureOk(
    await apiClient.DELETE('/api/v1/mcp-servers/{server_id}', {
      params: {
        path: { server_id: server.id },
        header: mutationHeaders(server.etag, requestId)
      }
    })
  );
export const getToolCall = async (id: string) =>
  unwrap(
    await apiClient.GET('/api/v1/mcp-tool-calls/{call_id}', {
      params: { path: { call_id: id } }
    })
  );
export const resolveToolCall = async (
  id: string,
  body: components['schemas']['MCPToolCallResolveRequest'],
  requestId: string
) =>
  unwrap(
    await apiClient.POST('/api/v1/mcp-tool-calls/{call_id}/resolve', {
      body,
      params: {
        path: { call_id: id },
        header: createHeaders(requestId)
      }
    })
  );
export const getRemoteTask = async (id: string) =>
  unwrap(
    await apiClient.GET('/api/v1/a2a-tasks/{task_id}/remote', {
      params: { path: { task_id: id } }
    })
  );
export const cancelRemoteTask = async (id: string) =>
  unwrap(
    await apiClient.POST('/api/v1/a2a-tasks/{task_id}/cancel', {
      params: { path: { task_id: id } }
    })
  );

export type MCPExecutableList = components['schemas']['MCPExecutableList'];
export type MCPExecutablePermission =
  components['schemas']['MCPExecutablePermission'];

export async function listMCPExecutables(
  signal?: AbortSignal
): Promise<MCPExecutableList> {
  return unwrap(await apiClient.GET('/api/v1/mcp-executables', { signal }));
}

export async function reviewMCPExecutable(
  name: string
): Promise<MCPExecutablePermission> {
  return unwrap(
    await apiClient.POST('/api/v1/mcp-executables/{executable}/review', {
      params: { path: { executable: name } }
    })
  );
}

export async function permitMCPExecutable(
  review: MCPExecutablePermission
): Promise<MCPExecutablePermission> {
  return unwrap(
    await apiClient.POST('/api/v1/mcp-executables/{executable}/permit', {
      params: { path: { executable: review.name } },
      body: { digest: review.digest, acknowledge_risk: true }
    })
  );
}

export async function revokeMCPExecutable(
  review: MCPExecutablePermission
): Promise<void> {
  ensureOk(
    await apiClient.DELETE(
      '/api/v1/mcp-executables/{executable}/permissions/{digest}',
      {
        params: { path: { executable: review.name, digest: review.digest } }
      }
    )
  );
}

export function needsReauthentication(error: unknown): boolean {
  return error instanceof ApiProblem && error.problem.status === 428;
}
