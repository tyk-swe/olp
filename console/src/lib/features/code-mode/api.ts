import type { components, paths } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectAll, collectCursorPages } from '#lib/management/pagination.js';
import {
  ApiProblem,
  ensureOk,
  unanswered,
  unwrap,
  unwrapPage,
  createHeaders,
  ifMatch,
  mutationHeaders,
  type Fetched
} from '#lib/management/http.js';

type Schemas = components['schemas'];
export type CodeAccount = Schemas['CodeAccount'];
export type CodeAllowanceWindow = Schemas['CodeAllowanceWindow'];
export type CodeAccountWrite = Schemas['CodeAccountWrite'];
export type CodePool = Schemas['CodePool'];
export type CodeResearchService = NonNullable<Schemas['CodeResearchTools']>['services'][number];
export type CodePoolWrite = Schemas['CodePoolWrite'];
export type CodeRoute = Schemas['CodeRoute'];
export type CodeRouteWrite = Schemas['CodeRouteWrite'];
export type CodeBudget = Schemas['CodeBudget'];
export type CodeBudgetWrite = Schemas['CodeBudgetWrite'];
export type CodeBinding = Schemas['CodeBinding'];
export type CodeAttempt = Schemas['CodeAttempt'];
export type CodeDecision = Schemas['CodeDecision'];
export type CodeClientConfiguration = Schemas['CodeClientConfiguration'];

export type CodeClient = CodeClientConfiguration['client'];
export type CodeClientPlatform = CodeClientConfiguration['platform'];

type CompatibilityRequest = Schemas['CodeClientCompatibilityRequest'];

export async function checkClientCompatibility(body: CompatibilityRequest, signal: AbortSignal) {
  return unwrap(await apiClient.POST('/api/v1/code/client-compatibility', { body, signal }));
}

export type CodeClientSelection = {
  client?: CodeClient;
  platform?: CodeClientPlatform;
  model?: string;
  plan_model?: string;
  small_model?: string;
};

export async function getCodeClientConfiguration(
  route: CodeRoute,
  gatewayURL: string,
  selection: CodeClientSelection = {},
  signal?: AbortSignal
): Promise<CodeClientConfiguration> {
  return unwrap(
    await apiClient.GET('/api/v1/code/routes/{id}/client-config', {
      params: { path: { id: route.id }, query: { gateway_url: gatewayURL, ...selection } },
      signal
    })
  );
}

export type CodeSave<Body> =
  | { kind: 'create'; body: Body; requestId: string }
  | { kind: 'update'; body: Body; current: { id: string; etag: string } };

type CodeCollectionPath =
  | '/api/v1/code/accounts'
  | '/api/v1/code/pools'
  | '/api/v1/code/routes'
  | '/api/v1/code/budgets'
  | '/api/v1/code/bindings'
  | '/api/v1/code/attempts'
  | '/api/v1/code/decisions'
  | '/api/v1/code/refusals'
  | '/api/v1/code/token-windows';
type CodeWritablePath = '/api/v1/code/accounts' | '/api/v1/code/pools' | '/api/v1/code/routes' | '/api/v1/code/budgets';
type CodeItemPath<Path extends CodeWritablePath> = `${Path}/{id}`;
type CodeQuery<Path extends CodeCollectionPath> = NonNullable<paths[Path]['get']['parameters']['query']>;
type CodeCollectionItem<Path extends CodeCollectionPath> =
  paths[Path]['get']['responses'][200]['content']['application/json']['items'][number];
type CodeCollectionPage<Path extends CodeCollectionPath> = {
  items: CodeCollectionItem<Path>[];
  next_cursor?: string | null;
};

export type CodeBindingsQuery = CodeQuery<'/api/v1/code/bindings'>;
export type CodeAttemptsQuery = CodeQuery<'/api/v1/code/attempts'>;
export type CodeDecisionsQuery = CodeQuery<'/api/v1/code/decisions'>;
export type CodeRefusalsQuery = CodeQuery<'/api/v1/code/refusals'>;
export type CodeTokenWindowsQuery = CodeQuery<'/api/v1/code/token-windows'>;
export type CodeFilters = CodeQuery<CodeCollectionPath>;

type CodeCollectionRequest = <Path extends CodeCollectionPath>(
  method: 'get',
  path: Path,
  init: { params: { query: CodeFilters }; signal?: AbortSignal }
) => Promise<Fetched<CodeCollectionPage<Path>>>;

const requestCodeCollection = apiClient.request as CodeCollectionRequest;

const listCodeCollection = async <Path extends CodeCollectionPath>(
  path: Path,
  query: CodeFilters,
  signal?: AbortSignal
) => unwrapPage(await requestCodeCollection('get', path, { params: { query }, signal }));

const listAllCodeResources = <Path extends CodeCollectionPath>(path: Path, projectId: string, signal?: AbortSignal) =>
  collectAll((query) =>
    requestCodeCollection('get', path, { params: { query: { ...query, project_id: projectId } }, signal })
  );

type CodeWriteBody<Path extends CodeWritablePath> = NonNullable<
  paths[Path]['post']['requestBody']
>['content']['application/json'];
type CodeWrite = CodeWriteBody<CodeWritablePath>;
type CodeWritten<Path extends CodeWritablePath> =
  paths[CodeItemPath<Path>]['put']['responses'][200]['content']['application/json'];

type PostCodeResource = <Path extends CodeWritablePath>(
  method: 'post',
  path: Path,
  init: { params: { header: ReturnType<typeof createHeaders> }; body: CodeWrite }
) => Promise<Fetched<CodeWritten<Path>>>;
type PutCodeResource = <Path extends CodeWritablePath>(
  method: 'put',
  path: CodeItemPath<Path>,
  init: { params: { path: { id: string }; header: ReturnType<typeof ifMatch> }; body: CodeWrite }
) => Promise<Fetched<CodeWritten<Path>>>;

const postCodeResource = apiClient.request as PostCodeResource;
const putCodeResource = apiClient.request as PutCodeResource;

const saveCodeResource = async <Path extends CodeWritablePath>(path: Path, command: CodeSave<CodeWrite>) => {
  if (command.kind === 'update') {
    return unwrap(
      await putCodeResource('put', `${path}/{id}` as CodeItemPath<Path>, {
        params: { path: { id: command.current.id }, header: ifMatch(command.current.etag) },
        body: command.body
      })
    );
  }
  return unwrap(
    await postCodeResource('post', path, { params: { header: createHeaders(command.requestId) }, body: command.body })
  );
};

export const listCodeAccounts = (filters: CodeQuery<'/api/v1/code/accounts'> = {}, signal?: AbortSignal) =>
  listCodeCollection('/api/v1/code/accounts', { limit: DEFAULT_PAGE_SIZE, ...filters }, signal);

export const listAllCodeAccounts = (projectId: string, signal?: AbortSignal): Promise<CodeAccount[]> =>
  listAllCodeResources('/api/v1/code/accounts', projectId, signal);

export const listPoolAccounts = (projectId: string, poolId: string, signal?: AbortSignal): Promise<CodeAccount[]> =>
  collectCursorPages((cursor) => listCodeAccounts({ project_id: projectId, pool_id: poolId, cursor }, signal));

export const saveCodeAccount = (command: CodeSave<CodeAccountWrite>) =>
  saveCodeResource('/api/v1/code/accounts', command);

export async function setCodeAccountDrain(account: Pick<CodeAccount, 'id' | 'etag'>, draining: boolean) {
  return unwrap(
    await apiClient.PUT('/api/v1/code/accounts/{id}/drain', {
      params: { path: { id: account.id }, header: ifMatch(account.etag) },
      body: { draining }
    })
  );
}

export const listCodePools = (filters: CodeQuery<'/api/v1/code/pools'> = {}, signal?: AbortSignal) =>
  listCodeCollection('/api/v1/code/pools', { limit: DEFAULT_PAGE_SIZE, ...filters }, signal);

export const listAllCodePools = (projectId: string, signal?: AbortSignal): Promise<CodePool[]> =>
  listAllCodeResources('/api/v1/code/pools', projectId, signal);

export const saveCodePool = (command: CodeSave<CodePoolWrite>) => saveCodeResource('/api/v1/code/pools', command);

export const listCodeRoutes = (filters: CodeQuery<'/api/v1/code/routes'> = {}, signal?: AbortSignal) =>
  listCodeCollection('/api/v1/code/routes', { limit: DEFAULT_PAGE_SIZE, ...filters }, signal);

export const listAllCodeRoutes = (projectId: string, signal?: AbortSignal): Promise<CodeRoute[]> =>
  listAllCodeResources('/api/v1/code/routes', projectId, signal);

export const saveCodeRoute = (command: CodeSave<CodeRouteWrite>) => saveCodeResource('/api/v1/code/routes', command);

export const listCodeBudgets = (filters: CodeQuery<'/api/v1/code/budgets'> = {}, signal?: AbortSignal) =>
  listCodeCollection('/api/v1/code/budgets', { limit: DEFAULT_PAGE_SIZE, ...filters }, signal);

export const saveCodeBudget = (command: CodeSave<CodeBudgetWrite>) => saveCodeResource('/api/v1/code/budgets', command);

export const listCodeBindings = (filters: CodeBindingsQuery = {}, signal?: AbortSignal) =>
  listCodeCollection('/api/v1/code/bindings', { limit: DEFAULT_PAGE_SIZE, ...filters }, signal);

export const listCodeAttempts = (filters: CodeAttemptsQuery = {}, signal?: AbortSignal) =>
  listCodeCollection('/api/v1/code/attempts', { limit: DEFAULT_PAGE_SIZE, ...filters }, signal);

export const listCodeDecisions = (filters: CodeDecisionsQuery = {}, signal?: AbortSignal) =>
  listCodeCollection('/api/v1/code/decisions', { limit: DEFAULT_PAGE_SIZE, ...filters }, signal);

export const listCodeRefusals = (filters: CodeRefusalsQuery = {}, signal?: AbortSignal) =>
  listCodeCollection('/api/v1/code/refusals', { limit: DEFAULT_PAGE_SIZE, ...filters }, signal);

export const listCodeTokenWindows = (filters: CodeTokenWindowsQuery = {}, signal?: AbortSignal) =>
  listCodeCollection('/api/v1/code/token-windows', { limit: DEFAULT_PAGE_SIZE, ...filters }, signal);

export async function publishCodeRoute(route: Pick<CodeRoute, 'id' | 'etag'>, requestId: string) {
  return unwrap(
    await apiClient.POST('/api/v1/code/routes/{id}/publish', {
      params: { path: { id: route.id }, header: mutationHeaders(route.etag, requestId) }
    })
  );
}

export async function publishCodeRouteWithRecovery(
  route: Pick<CodeRoute, 'id' | 'etag'>,
  requestId: string,
  onPending: (requestId: string | null) => void
): Promise<CodeRoute> {
  onPending(requestId);
  try {
    const published = await publishCodeRoute(route, requestId);
    onPending(null);
    return published;
  } catch (cause) {
    if (!(unanswered(cause) || !(cause instanceof ApiProblem))) {
      onPending(null);
    }
    throw cause;
  }
}

export async function listCodeRevisions(id: string, cursor?: string, signal?: AbortSignal) {
  return unwrapPage(
    await apiClient.GET('/api/v1/code/routes/{id}/revisions', {
      params: { path: { id }, query: { limit: DEFAULT_PAGE_SIZE, cursor } },
      signal
    })
  );
}

export async function retireCodeBinding(id: string, requestId: string) {
  ensureOk(
    await apiClient.POST('/api/v1/code/bindings/{id}/retire', {
      params: { path: { id }, header: createHeaders(requestId) }
    })
  );
}

const root = ['code-mode'] as const;
export const codeKeys = {
  root,
  collection: (name: string, filters: CodeFilters) => [...root, name, filters] as const,
  allAccounts: (projectId: string) => [...root, 'accounts', 'all', projectId] as const,
  poolAccounts: (projectId: string, poolId: string) => [...root, 'pool-accounts', projectId, poolId] as const,
  allPools: (projectId: string) => [...root, 'pools', 'all', projectId] as const,
  allRoutes: (projectId: string) => [...root, 'routes', 'all', projectId] as const,
  attemptDecisions: (projectId: string, attemptIds: readonly string[]) =>
    [...root, 'decisions', { project_id: projectId }, attemptIds] as const,
  inventory: (project: string, kind: string) => [...root, 'inventory', project, kind] as const,
  revisions: (id: string, cursor?: string) => [...root, 'revisions', id, cursor ?? ''] as const,
  compatibility: (input: CompatibilityRequest) => [...root, 'compatibility', input] as const,
  configuration: (id: string, revision: string, gatewayURL: string, selection: CodeClientSelection) =>
    [...root, 'configuration', id, revision, gatewayURL, selection] as const
};
