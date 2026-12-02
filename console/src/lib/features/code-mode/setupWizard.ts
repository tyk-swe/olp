import { ApiProblem, unanswered } from '#lib/management/http.js';
import {
  publishCodeRoute,
  saveCodeAccount,
  saveCodePool,
  saveCodeRoute,
  type CodeAccount,
  type CodePool,
  type CodeRoute
} from './api';
import { validatePool, validateRoute } from './drafts';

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
  requiresAntigravityOptIn: boolean;
  chatToAntigravity: boolean;
};

export type WizardProgress = {
  account: CodeAccount | null;
  pool: CodePool | null;
  route: CodeRoute | null;
  pendingPublishRequestId?: string | null;
};

export function validateWizardStep2(input: WizardSubmission): string | null {
  if (input.requiresAntigravityOptIn && !input.chatToAntigravity) {
    return 'Enable Chat Completions translation through Antigravity so clients can use this Antigravity route.';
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
    chatToCodex: false,
    messagesToCodex: false,
    codexCLIIdentity: false,
    chatToAntigravity: input.chatToAntigravity,
    research: false,
    researchAccount: '',
    researchAccounts: [],
    researchServices: []
  });
  if (!routeCheck.ok) {
    return (
      Object.values(routeCheck.fieldErrors).find(Boolean) ??
      routeCheck.formError ??
      'Check route settings.'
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
      return (
        Object.values(poolCheck.fieldErrors).find(Boolean) ??
        poolCheck.formError ??
        'Check pool settings.'
      );
    }
  }
  return null;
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
    owner_user_id:
      kind === 'personal'
        ? (progress.pool?.owner_user_id ?? (input.userId || null))
        : null,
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
  onProgress({ ...state, route, pendingPublishRequestId: publishRequestId });
  try {
    const published = await publishCodeRoute(
      { id: route.id, etag: route.etag },
      publishRequestId
    );
    onProgress({ ...state, route: published, pendingPublishRequestId: null });
    return published;
  } catch (cause) {
    if (!(unanswered(cause) || !(cause instanceof ApiProblem))) {
      onProgress({ ...state, route, pendingPublishRequestId: null });
    }
    throw cause;
  }
}

export async function runWizardProvision(
  input: WizardSubmission,
  requestId: string,
  progress: WizardProgress,
  onProgress: (next: WizardProgress) => void
): Promise<CodeRoute> {
  if (progress.route && progress.pendingPublishRequestId) {
    return finishWizardPublish(
      progress,
      progress.route,
      progress.pendingPublishRequestId,
      onProgress
    );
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
    chat_to_codex: false,
    messages_to_codex: false,
    codex_cli_identity: false,
    chat_to_antigravity: input.chatToAntigravity,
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
  return finishWizardPublish(
    state,
    savedRoute,
    `${requestId}-publish`,
    onProgress
  );
}
