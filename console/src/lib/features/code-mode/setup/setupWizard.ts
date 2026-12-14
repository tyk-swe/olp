import { formProblem, type Validation } from '#lib/editing/validation.js';
import {
  publishCodeRouteWithRecovery,
  saveCodeAccount,
  saveCodePool,
  saveCodeRoute,
  type CodeAccount,
  type CodePool,
  type CodeRoute
} from '#lib/features/code-mode/api.js';
import { validatePool } from '#lib/features/code-mode/drafts.js';
import { validateRoute } from '#lib/features/code-mode/routes/routeDraft.js';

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

export type WizardProgress = {
  account: CodeAccount | null;
  pool: CodePool | null;
  route: CodeRoute | null;
  pendingPublishRequestId?: string | null;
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

export function validateWizardStep2(
  input: WizardSubmission,
  paired = false,
  canCreatePool = true
): Validation<WizardSubmission, never> {
  if (input.poolMode === 'new' && paired && (!canCreatePool || input.poolKind !== 'personal'))
    return formProblem('Only the runner owner can add this account to a new personal pool.');
  if (!input.models.length)
    return formProblem('No supported text models are available for this account in the selected pool.');
  if (input.translationProvider && !input.translation) {
    return formProblem(`Enable protocol translation so clients can use this ${input.translationProvider} route.`);
  }
  const routeCheck = validateRoute({
    projectId: input.projectId,
    slug: input.routeSlug.trim(),
    poolId: input.poolMode === 'existing' ? input.selectedPoolId : 'pending',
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
    translation: input.translation,
    research: false,
    researchAccount: '',
    researchAccounts: [],
    researchServices: []
  });
  if (!routeCheck.ok) {
    return formProblem(
      Object.values(routeCheck.fieldErrors).find(Boolean) ?? routeCheck.formError ?? 'Check route settings.'
    );
  }
  if (input.poolMode === 'new') {
    const poolCheck = validatePool({
      projectId: input.projectId,
      name: input.poolName,
      kind: input.poolKind,
      owner: input.userId,
      accountIds: ['pending'],
      accountWeights: {},
      keyIds: input.keyIds
    });
    if (!poolCheck.ok) {
      return formProblem(
        Object.values(poolCheck.fieldErrors).find(Boolean) ?? poolCheck.formError ?? 'Check pool settings.'
      );
    }
  }
  return { ok: true, value: input };
}

async function ensureWizardAccount(
  input: WizardSubmission,
  requestId: string,
  progress: WizardProgress
): Promise<{ accountId: string; account: CodeAccount | null }> {
  if (input.accountMode === 'existing') {
    return { accountId: input.selectedAccountId, account: progress.account };
  }
  const body = {
    project_id: input.projectId,
    name: input.accountName,
    provider_id: input.providerId,
    credential_id: input.credentialId,
    models: input.models,
    cycle_anchor: null,
    max_concurrency: null,
    enabled: true,
    extra_usage_enabled: null
  };
  const saved = await saveCodeAccount(
    progress.account
      ? { kind: 'update', current: progress.account, body }
      : { kind: 'create', requestId: `${requestId}-account`, body }
  );
  return { accountId: saved.id, account: saved };
}

async function ensureWizardPool(
  input: WizardSubmission,
  accountId: string,
  requestId: string,
  progress: WizardProgress
): Promise<{ poolId: string; pool: CodePool | null }> {
  if (input.poolMode === 'existing') {
    return { poolId: input.selectedPoolId, pool: progress.pool };
  }
  const kind = progress.pool?.kind ?? input.poolKind;
  const body = {
    project_id: input.projectId,
    name: input.poolName,
    kind,
    owner_user_id: kind === 'personal' ? (progress.pool?.owner_user_id ?? (input.userId || null)) : null,
    account_ids: [accountId],
    account_weights: { [accountId]: 1 },
    api_key_ids: input.keyIds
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
  publishRequestId: string,
  onProgress: (next: WizardProgress) => void
): Promise<CodeRoute> {
  const published = await publishCodeRouteWithRecovery(route, publishRequestId, (pending) =>
    onProgress({ ...state, route, pendingPublishRequestId: pending })
  );
  onProgress({ ...state, route: published, pendingPublishRequestId: null });
  return published;
}

export async function runWizardProvision(
  input: WizardSubmission,
  requestId: string,
  progress: WizardProgress,
  onProgress: (next: WizardProgress) => void
): Promise<CodeRoute> {
  if (progress.route && progress.pendingPublishRequestId) {
    return finishWizardPublish(progress, progress.route, progress.pendingPublishRequestId, onProgress);
  }
  let state = progress;
  const acct = await ensureWizardAccount(input, requestId, state);
  state = { ...state, account: acct.account };
  onProgress(state);

  const pool = await ensureWizardPool(input, acct.accountId, requestId, state);
  state = { ...state, pool: pool.pool };
  onProgress(state);

  const routeBody = {
    project_id: input.projectId,
    slug: state.route?.slug ?? input.routeSlug,
    pool_id: pool.poolId,
    models: input.models,
    enabled: true,
    paid_participation: false,
    paid_targets: {},
    paid_fallback_targets: {},
    aliases: {},
    model_rewriting: false,
    model_pools: {},
    codex_cli_identity: false,
    translation: input.translation,
    initial_recovery_attempts: 0,
    tools: null,
    max_body_bytes: null
  };
  const savedRoute = await saveCodeRoute(
    state.route
      ? { kind: 'update', current: state.route, body: routeBody }
      : { kind: 'create', requestId: `${requestId}-route`, body: routeBody }
  );
  state = { ...state, route: savedRoute };
  return finishWizardPublish(state, savedRoute, `${requestId}-publish`, onProgress);
}
