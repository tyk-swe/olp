import { publicationCollections, type PublicationKind } from '#lib/domain/publications/api.js';
import { apiClient } from '#lib/session/client.js';
import type { components } from '#lib/management/schema.js';
import { ensureOk, unwrap, createHeaders, mutationHeaders } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';

export type Publication = components['schemas']['AgentPublication'];
export type Draft = components['schemas']['AgentPublicationWrite'];
export type ToolPin = components['schemas']['AgentToolPin'];
export type Revision = components['schemas']['AgentPublicationRevision'];
export type RevisionSummary = components['schemas']['AgentPublicationRevisionSummary'];
export type PromptDefinition = components['schemas']['PromptDefinition'];
export type PublicationLabel = NonNullable<Revision['labels']>[number];
export type PromptLabelTarget = components['schemas']['PromptLabelTarget'];
export type PromptRevisionMetrics = components['schemas']['PromptRevisionMetrics'];
export type PromptMetricsReport = components['schemas']['PromptMetricsReport'];
export type PromptCollection = components['schemas']['PromptCollection'];
export type PromptCollectionWrite = components['schemas']['PromptCollectionWrite'];
export type PromptShare = components['schemas']['PromptShare'];
export type PromptShareWrite = components['schemas']['PromptShareWrite'];
export type PromptForkWrite = components['schemas']['PromptForkWrite'];
export type PublicationIdentity = Pick<Publication, 'id' | 'etag'>;
export type PublicationCommand =
  | { action: 'create'; kind: PublicationKind; input: Draft }
  | { action: 'update'; kind: PublicationKind; observed: PublicationIdentity; input: Draft }
  | { action: 'publish' | 'retire'; kind: PublicationKind; observed: PublicationIdentity }
  | { action: 'label'; observed: PublicationIdentity; label: PublicationLabel; revision: string };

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
const revisionCollections = {
  toolsets: '/api/v1/toolsets/{publication_id}/revisions',
  agents: '/api/v1/agents/{publication_id}/revisions',
  prompts: '/api/v1/prompts/{publication_id}/revisions'
} as const;
const revisions = {
  toolsets: '/api/v1/toolsets/{publication_id}/revisions/{revision_id}',
  agents: '/api/v1/agents/{publication_id}/revisions/{revision_id}',
  prompts: '/api/v1/prompts/{publication_id}/revisions/{revision_id}'
} as const;

export const getPublication = async (kind: PublicationKind, id: string) =>
  unwrap(await apiClient.GET(details[kind], { params: { path: { publication_id: id } } }));
export const listRevisions = (kind: PublicationKind, id: string, signal?: AbortSignal) =>
  collectAll((query) =>
    apiClient.GET(revisionCollections[kind], { params: { path: { publication_id: id }, query }, signal })
  );
export const getRevision = async (kind: PublicationKind, id: string, revision: string, signal?: AbortSignal) =>
  unwrap(
    await apiClient.GET(revisions[kind], { params: { path: { publication_id: id, revision_id: revision } }, signal })
  );

export const getPromptMetrics = async (
  id: string,
  query?: { start?: string; end?: string; label?: PublicationLabel },
  signal?: AbortSignal
) =>
  unwrap(
    await apiClient.GET('/api/v1/prompts/{publication_id}/metrics', {
      params: { path: { publication_id: id }, query },
      signal
    })
  );

export async function setPromptLabelSplit(
  current: PublicationIdentity,
  label: PublicationLabel,
  targets: PromptLabelTarget[],
  allowIncompatibleVariables: boolean,
  requestId: string
) {
  return unwrap(
    await apiClient.PUT('/api/v1/prompts/{publication_id}/labels/{label}', {
      params: { path: { publication_id: current.id, label }, header: mutationHeaders(current.etag, requestId) },
      body: { targets, ...(allowIncompatibleVariables ? { allow_incompatible_variables: true } : {}) }
    })
  );
}

export async function createPromptCollection(input: PromptCollectionWrite, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/prompt-collections', { params: { header: createHeaders(requestId) }, body: input })
  );
}

export async function updatePromptCollection(
  current: Pick<PromptCollection, 'id' | 'etag'>,
  input: PromptCollectionWrite,
  requestId: string
) {
  return unwrap(
    await apiClient.PUT('/api/v1/prompt-collections/{collection_id}', {
      params: { path: { collection_id: current.id }, header: mutationHeaders(current.etag, requestId) },
      body: input
    })
  );
}

export async function deletePromptCollection(current: Pick<PromptCollection, 'id' | 'etag'>, requestId: string) {
  ensureOk(
    await apiClient.DELETE('/api/v1/prompt-collections/{collection_id}', {
      params: { path: { collection_id: current.id }, header: mutationHeaders(current.etag, requestId) }
    })
  );
}

export async function createPromptShare(publicationId: string, input: PromptShareWrite, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/prompts/{publication_id}/shares', {
      params: { path: { publication_id: publicationId }, header: createHeaders(requestId) },
      body: input
    })
  );
}

export async function deletePromptShare(publicationId: string, shareId: string, requestId: string) {
  ensureOk(
    await apiClient.DELETE('/api/v1/prompts/{publication_id}/shares/{share_id}', {
      params: { path: { publication_id: publicationId, share_id: shareId }, header: createHeaders(requestId) }
    })
  );
}

export async function forkPrompt(publicationId: string, input: PromptForkWrite, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/prompts/{publication_id}/fork', {
      params: { path: { publication_id: publicationId }, header: createHeaders(requestId) },
      body: input
    })
  );
}

async function savePublication(
  kind: PublicationKind,
  current: PublicationIdentity | null,
  input: Draft,
  requestId: string
) {
  return current
    ? unwrap(
        await apiClient.PUT(details[kind], {
          params: { path: { publication_id: current.id }, header: mutationHeaders(current.etag, requestId) },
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
async function publish(kind: PublicationKind, current: PublicationIdentity, requestId: string) {
  return unwrap(
    await apiClient.POST(publications[kind], {
      params: { path: { publication_id: current.id }, header: mutationHeaders(current.etag, requestId) }
    })
  );
}
async function retire(kind: PublicationKind, current: PublicationIdentity, requestId: string) {
  ensureOk(
    await apiClient.DELETE(details[kind], {
      params: { path: { publication_id: current.id }, header: mutationHeaders(current.etag, requestId) }
    })
  );
}
async function setLabel(current: PublicationIdentity, label: PublicationLabel, revision: string, requestId: string) {
  return unwrap(
    await apiClient.PUT('/api/v1/prompts/{publication_id}/labels/{label}', {
      params: { path: { publication_id: current.id, label }, header: mutationHeaders(current.etag, requestId) },
      body: { revision_id: revision }
    })
  );
}

export type PublicationReceipt =
  { kind: 'updated'; publication: Publication; notice: string } | { kind: 'retired'; id: string; notice: string };

export async function executePublication(command: PublicationCommand, requestId: string): Promise<PublicationReceipt> {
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
      return { kind: 'retired', id: command.observed.id, notice: 'Publication configuration updated.' };
    case 'label':
      return {
        kind: 'updated',
        publication: await setLabel(command.observed, command.label, command.revision, requestId),
        notice: 'Publication configuration updated.'
      };
  }
}
