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
};

export type WizardProgress = {
  account: CodeAccount | null;
  pool: CodePool | null;
};

export function validateWizardStep2(input: WizardSubmission): string | null {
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
    chatToAntigravity: false,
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

export async function runWizardProvision(
  input: WizardSubmission,
  requestId: string,
  progress: WizardProgress,
  onProgress: (next: WizardProgress) => void
): Promise<CodeRoute> {
  let accountId =
    input.accountMode === 'existing'
      ? input.selectedAccountId
      : (progress.account?.id ?? '');
  if (input.accountMode === 'new' && !accountId) {
    const saved = await saveCodeAccount({
      kind: 'create',
      requestId: `${requestId}-account`,
      body: {
        project_id: input.projectId,
        name: input.accountName,
        provider_id: input.providerId,
        credential_id: input.credentialId,
        models: input.models,
        cycle_anchor: null,
        max_concurrency: null,
        enabled: true,
        extra_usage_enabled: null
      }
    });
    onProgress({ ...progress, account: saved });
    accountId = saved.id;
  }

  let poolId =
    input.poolMode === 'existing'
      ? input.selectedPoolId
      : (progress.pool?.id ?? '');
  if (input.poolMode === 'new' && !poolId) {
    const savedPool = await saveCodePool({
      kind: 'create',
      requestId: `${requestId}-pool`,
      body: {
        project_id: input.projectId,
        name: input.poolName,
        kind: input.poolKind,
        owner_user_id:
          input.poolKind === 'personal' ? input.userId || null : null,
        account_ids: [accountId],
        account_weights: { [accountId]: 1 },
        api_key_ids: input.keyIds
      }
    });
    onProgress({ account: progress.account, pool: savedPool });
    poolId = savedPool.id;
  }

  const savedRoute = await saveCodeRoute({
    kind: 'create',
    requestId: `${requestId}-route`,
    body: {
      project_id: input.projectId,
      slug: input.routeSlug,
      pool_id: poolId,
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
      chat_to_antigravity: false,
      initial_recovery_attempts: 0,
      tools: null,
      max_body_bytes: null
    }
  });
  return publishCodeRoute(
    { id: savedRoute.id, etag: savedRoute.etag },
    `${requestId}-publish`
  );
}
