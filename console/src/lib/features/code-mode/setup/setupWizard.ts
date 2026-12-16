import type { ApiKey } from '#lib/domain/api-keys/api.js';
import type { ProjectRouteGroups } from '#lib/domain/projects/api.js';
import { isApiKeyUsable } from '#lib/features/access/api-keys/apiKeyLifecycle.js';
import { formProblem, type FieldErrors, type Validation } from '#lib/editing/validation.js';
import {
  publishCodeRouteWithRecovery,
  saveCodeAccount,
  saveCodePool,
  saveCodeRoute,
  type CodeAccount,
  type CodeAccountWrite,
  type CodePool,
  type CodePoolWrite,
  type CodeRoute,
  type CodeRouteWrite
} from '#lib/features/code-mode/api.js';
import { validateAccount, validatePoolSettings } from '#lib/features/code-mode/drafts.js';
import { validateRouteSettings } from '#lib/features/code-mode/routes/routeDraft.js';

export type KeyChoice = 'existing' | 'create' | 'later';

export function supportsCodeRoute(key: ApiKey, slug: string, groups?: ProjectRouteGroups['groups']): boolean {
  if (!isApiKeyUsable(key) || key.paused_at || !key.scopes.includes('inference')) return false;
  const allowedGroups = key.allowed_route_groups ?? [];
  return (
    (!key.allowed_routes.length && !allowedGroups.length) ||
    key.allowed_routes.includes(slug) ||
    allowedGroups.some((name) => groups?.[name]?.includes(slug))
  );
}

export type WizardSubmission = {
  projectId: string;
  userId: string;
  accountMode: 'new' | 'existing';
  selectedAccountId: string;
  providerId: string;
  credentialId: string;
  accountName: string;
  models: string[];
  poolMode: 'new' | 'existing';
  selectedPoolId: string;
  poolName: string;
  poolKind: CodePool['kind'];
  keyIds: string[];
  routeSlug: string;
  translationProvider: 'Antigravity' | 'Google Gemini' | null;
  translation: boolean;
};

type PendingPublish = { requestId: string; plan: WizardPlan };

export type WizardProgress = {
  account: CodeAccount | null;
  pool: CodePool | null;
  route: CodeRoute | null;
  pendingPublish?: PendingPublish;
};

export function validateExistingAccount(
  account: CodeAccount | undefined,
  pool: CodePool | null,
  canCreatePool: boolean,
  reusablePools: readonly CodePool[],
  loading: boolean
): Validation<CodeAccount, never> {
  if (!account) return formProblem('Choose an account to continue.');
  if (pool && !pool.account_ids.includes(account.id) && account.runner?.placement === 'paired')
    return formProblem('A paired account can only be added to a new personal pool.');
  if (!canCreatePool && !pool && !reusablePools.length)
    return formProblem(
      loading
        ? 'Your pools and paired accounts are loading. Try again in a moment.'
        : 'No approved models are available in an existing pool. Only the runner owner can create a personal pool. Use Sharing for a shared pool.'
    );
  return { ok: true, value: account };
}

type WizardPlan = {
  account: string | CodeAccountWrite;
  pool: string | Omit<CodePoolWrite, 'account_ids' | 'account_weights'>;
  route: Omit<CodeRouteWrite, 'pool_id'>;
};

export function validateWizardAccount(
  input: Pick<WizardSubmission, 'projectId' | 'accountName' | 'providerId' | 'credentialId' | 'models'>
) {
  return validateAccount({
    projectId: input.projectId,
    name: input.accountName,
    providerId: input.providerId,
    credentialId: input.credentialId,
    models: input.models,
    qwenTokenPlan: false,
    cycleAnchor: '',
    maxConcurrency: undefined,
    enabled: true,
    extraUsageAdapter: null,
    extraUsage: '',
    recordedExtraUsage: null
  });
}

function wizardProblem(
  { fieldErrors, formError }: { fieldErrors: FieldErrors<string>; formError?: string },
  fallback: string
) {
  return formProblem(Object.values(fieldErrors).find(Boolean) ?? formError ?? fallback);
}

function existingId(id: string, message: string): Validation<string, never> {
  return id ? { ok: true, value: id } : formProblem(message);
}

export function validateWizardStep2(
  input: WizardSubmission,
  paired = false,
  canCreatePool = true
): Validation<WizardPlan, never> {
  if (input.poolMode === 'new' && paired && (!canCreatePool || input.poolKind !== 'personal'))
    return formProblem('Only the runner owner can add this account to a new personal pool.');
  if (!input.models.length)
    return formProblem('No supported text models are available for this account in the selected pool.');

  const account =
    input.accountMode === 'new'
      ? validateWizardAccount(input)
      : existingId(input.selectedAccountId, 'Choose an account to continue.');
  if (!account.ok) return wizardProblem(account, 'Check account settings.');

  const route = validateRouteSettings({
    projectId: input.projectId,
    slug: input.routeSlug,
    maxBodyBytes: '',
    models: input.models,
    paidParticipation: false,
    paidTargets: {},
    paidFallbackTargets: {},
    enabled: true,
    modelRewriting: false,
    aliases: [],
    modelPools: [],
    recoveryAttempts: 0,
    codexCLIIdentity: false,
    translation: Boolean(input.translationProvider) || input.translation,
    research: false,
    researchAccount: '',
    researchAccounts: [],
    researchServices: []
  });
  if (!route.ok) return wizardProblem(route, 'Check route settings.');

  const pool =
    input.poolMode === 'new'
      ? validatePoolSettings({
          projectId: input.projectId,
          name: input.poolName,
          kind: input.poolKind,
          owner: input.userId,
          keyIds: input.keyIds
        })
      : existingId(input.selectedPoolId, 'Choose an account pool.');
  if (!pool.ok) return wizardProblem(pool, 'Check pool settings.');

  return { ok: true, value: { account: account.value, pool: pool.value, route: route.value } };
}

async function ensureWizardAccount(
  body: WizardPlan['account'],
  requestId: string,
  progress: WizardProgress
): Promise<{ accountId: string; account: CodeAccount | null }> {
  if (typeof body === 'string') return { accountId: body, account: progress.account };
  const saved = await saveCodeAccount(
    progress.account
      ? { kind: 'update', current: progress.account, body }
      : { kind: 'create', requestId: `${requestId}-account`, body }
  );
  return { accountId: saved.id, account: saved };
}

async function ensureWizardPool(
  pool: WizardPlan['pool'],
  accountId: string,
  requestId: string,
  progress: WizardProgress
): Promise<{ poolId: string; pool: CodePool | null }> {
  if (typeof pool === 'string') return { poolId: pool, pool: progress.pool };
  const body = {
    ...pool,
    owner_user_id: pool.kind === 'personal' ? (progress.pool?.owner_user_id ?? pool.owner_user_id) : null,
    account_ids: [accountId],
    account_weights: { [accountId]: 1 }
  };
  const saved = await saveCodePool(
    progress.pool
      ? { kind: 'update', current: progress.pool, body }
      : { kind: 'create', requestId: `${requestId}-pool`, body }
  );
  return { poolId: saved.id, pool: saved };
}

async function finishWizardPublish(
  state: WizardProgress,
  route: CodeRoute,
  pending: PendingPublish,
  onProgress: (next: WizardProgress) => void
): Promise<CodeRoute> {
  const published = await publishCodeRouteWithRecovery(route, pending.requestId, (requestId) =>
    onProgress({ ...state, route, pendingPublish: requestId ? pending : undefined })
  );
  onProgress({ ...state, route: published, pendingPublish: undefined });
  return published;
}

export async function runWizardProvision(
  plan: WizardPlan,
  requestId: string,
  progress: WizardProgress,
  onProgress: (next: WizardProgress) => void
): Promise<CodeRoute> {
  if (progress.route && progress.pendingPublish) {
    return finishWizardPublish(progress, progress.route, progress.pendingPublish, onProgress);
  }
  const savedAccount = await ensureWizardAccount(plan.account, requestId, progress);
  const withAccount = { ...progress, account: savedAccount.account };
  onProgress(withAccount);

  const savedPool = await ensureWizardPool(plan.pool, savedAccount.accountId, requestId, withAccount);
  const withPool = { ...withAccount, pool: savedPool.pool };
  onProgress(withPool);

  const routeBody = { ...plan.route, pool_id: savedPool.poolId };
  const savedRoute = await saveCodeRoute(
    progress.route
      ? { kind: 'update', current: progress.route, body: routeBody }
      : { kind: 'create', requestId: `${requestId}-route`, body: routeBody }
  );
  return finishWizardPublish(withPool, savedRoute, { plan, requestId: `${requestId}-publish` }, onProgress);
}
