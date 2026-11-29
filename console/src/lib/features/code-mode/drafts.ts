import { formProblem, type Validation } from '#lib/editing/validation.js';
import { validRouteSlug } from '#lib/routeIdentity.js';
import type {
  CodeAccount,
  CodeAccountWrite,
  CodeBudgetWrite,
  CodePool,
  CodePoolWrite,
  CodeResearchService,
  CodeRouteWrite
} from '#lib/features/code-mode/api.js';
import { extraUsageValue, nativeModels, tokenLimit } from './presentation';

export type ResourceEditorProps<Current> = {
  current?: Current;
  projectId: string;
  allowed: boolean;
  onDraftChange: (dirty: boolean) => void;
  onSaved: () => Promise<void>;
  onCancel: () => void;
};

export function validateAccount(draft: {
  projectId: string;
  name: string;
  providerId: string;
  credentialId: string;
  models: string;
  qwenTokenPlan: boolean;
  cycleAnchor: string;
  maxConcurrency: number | undefined;
  enabled: boolean;
  extraUsageAdapter: string | null;
  extraUsage: string;
  recordedExtraUsage: boolean | null | undefined;
}): Validation<CodeAccountWrite, never> {
  const checkedModels = nativeModels(draft.models);
  if (!checkedModels.ok) return checkedModels;
  return {
    ok: true,
    value: {
      project_id: draft.projectId,
      name: draft.name,
      provider_id: draft.providerId,
      credential_id: draft.credentialId,
      models: checkedModels.value,
      cycle_anchor:
        draft.qwenTokenPlan && draft.cycleAnchor ? draft.cycleAnchor : null,
      max_concurrency: draft.maxConcurrency ?? null,
      enabled: draft.enabled,
      extra_usage_enabled: extraUsageValue(
        draft.extraUsageAdapter,
        draft.extraUsage,
        draft.recordedExtraUsage
      )
    }
  };
}

export function validateBudget(draft: {
  projectId: string;
  routeId: string;
  keyId: string;
  daily: string;
  monthly: string;
  enabled: boolean;
}): Validation<CodeBudgetWrite, never> {
  const dailyTokens = tokenLimit(draft.daily);
  if (!dailyTokens.ok) return dailyTokens;
  const monthlyTokens = tokenLimit(draft.monthly);
  if (!monthlyTokens.ok) return monthlyTokens;
  if (dailyTokens.value === null && monthlyTokens.value === null)
    return formProblem('Set at least one daily or monthly token limit.');
  return {
    ok: true,
    value: {
      project_id: draft.projectId,
      route_id: draft.routeId || null,
      api_key_id: draft.keyId || null,
      daily_tokens: dailyTokens.value,
      monthly_tokens: monthlyTokens.value,
      enabled: draft.enabled
    }
  };
}

export function validatePool(draft: {
  projectId: string;
  name: string;
  kind: CodePool['kind'];
  owner: string;
  accountIds: readonly string[];
  accountWeights: Readonly<Record<string, number>>;
  keyIds: readonly string[];
}): Validation<CodePoolWrite, never> {
  if (draft.accountIds.length > 100 || draft.keyIds.length > 100)
    return formProblem(
      'A pool accepts at most 100 accounts and 100 explicit keys.'
    );
  return {
    ok: true,
    value: {
      project_id: draft.projectId,
      name: draft.name,
      kind: draft.kind,
      owner_user_id: draft.kind === 'personal' ? draft.owner : null,
      account_ids: [...draft.accountIds],
      account_weights: Object.fromEntries(
        draft.accountIds.map((id) => [id, draft.accountWeights[id] ?? 1])
      ),
      api_key_ids: [...draft.keyIds]
    }
  };
}

function parseAliases(
  value: string,
  models: readonly string[],
  rewriting: boolean
): Validation<Record<string, string>, never> {
  const entries = value
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean)
    .map((line) => line.split('=').map((part) => part.trim()));
  if (
    !entries.every(
      (entry): entry is [string, string] =>
        entry.length === 2 &&
        !!entry[0] &&
        !!entry[1] &&
        /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$/.test(entry[0]) &&
        !models.includes(entry[0]) &&
        models.includes(entry[1])
    )
  )
    return formProblem(
      'Use one distinct alias=native-model per line, targeting a listed native model.'
    );
  if (entries.length && !rewriting)
    return formProblem('Enable model rewriting to publish aliases.');
  if (
    entries.length > 100 ||
    new Set(entries.map(([alias]) => alias)).size !== entries.length
  )
    return formProblem('Use up to 100 unique aliases.');
  return { ok: true, value: Object.fromEntries(entries) };
}

function parseModelPools(
  value: string,
  models: readonly string[],
  aliases: Readonly<Record<string, string>>,
  rewriting: boolean
): Validation<Record<string, string[]>, never> {
  const entries = value
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean)
    .map((line) => line.split('=').map((part) => part.trim()));
  if (
    !entries.every(
      (entry): entry is [string, string] =>
        entry.length === 2 && !!entry[0] && !!entry[1]
    )
  )
    return formProblem('Use public-model=primary,alternate per line.');
  const pools = entries.map(
    ([publicName, targets]) =>
      [publicName, targets.split(',').map((target) => target.trim())] as const
  );
  if (pools.length && !rewriting)
    return formProblem('Enable model rewriting to publish model pools.');
  if (
    pools.length > 100 ||
    new Set(pools.map(([publicName]) => publicName)).size !== pools.length ||
    !pools.every(([publicName, targets]) => {
      const primary = models.includes(publicName)
        ? publicName
        : aliases[publicName];
      return (
        !!primary &&
        targets.length >= 2 &&
        targets.length <= 100 &&
        targets[0] === primary &&
        new Set(targets).size === targets.length &&
        targets.every((target) => models.includes(target))
      );
    })
  )
    return formProblem(
      'Use distinct published native targets, starting with the public model’s normal exact target.'
    );
  return { ok: true, value: Object.fromEntries(pools) };
}

type PaidTargets = NonNullable<CodeRouteWrite['paid_targets']>;

function validatePaidTargets(
  paidParticipation: boolean,
  routeModels: readonly string[],
  paidTargets: PaidTargets,
  paidFallbackTargets: PaidTargets,
  recoveryAttempts: number
): Validation<{ targets: PaidTargets; fallbackTargets: PaidTargets }, never> {
  const selectedTargets = (values: PaidTargets): PaidTargets =>
    paidParticipation
      ? Object.fromEntries(
          routeModels.flatMap((model) =>
            values[model]?.provider_id ? [[model, values[model]]] : []
          )
        )
      : {};
  const targets = selectedTargets(paidTargets);
  const fallbackTargets = selectedTargets(paidFallbackTargets);
  if (
    Object.values({ ...targets, ...fallbackTargets }).some(
      (target) => !target.slot_id
    )
  )
    return formProblem('Choose a credential slot for every paid API target.');
  if (Object.keys(fallbackTargets).length && !recoveryAttempts)
    return formProblem(
      'Enable bounded recovery before selecting paid fallback targets.'
    );
  if (Object.keys(fallbackTargets).some((model) => !!targets[model]))
    return formProblem(
      'Choose either direct paid selection or subscription-first fallback for each native model.'
    );
  return { ok: true, value: { targets, fallbackTargets } };
}

export function validateRoute(draft: {
  projectId: string;
  slug: string;
  poolId: string;
  maxBodyBytes: string;
  models: string;
  paidParticipation: boolean;
  paidTargets: PaidTargets;
  paidFallbackTargets: PaidTargets;
  enabled: boolean;
  modelRewriting: boolean;
  aliases: string;
  modelPools: string;
  recoveryAttempts: number;
  chatToCodex: boolean;
  messagesToCodex: boolean;
  codexCLIIdentity: boolean;
  chatToAntigravity: boolean;
  research: boolean;
  researchAccount: string;
  researchAccounts: readonly CodeAccount[];
  researchServices: readonly CodeResearchService[];
}): Validation<CodeRouteWrite, never> {
  if (!validRouteSlug(draft.slug))
    return formProblem(
      'Use a route slug of 1–100 lowercase letters, numbers, dots, underscores or hyphens, starting with a letter or number.'
    );
  if (
    draft.maxBodyBytes &&
    (!/^\d+$/.test(draft.maxBodyBytes) ||
      Number(draft.maxBodyBytes) < 1 ||
      Number(draft.maxBodyBytes) > 1073741824)
  )
    return formProblem(
      'Use a body limit from 1 to 1073741824 bytes, or leave it empty.'
    );
  if (
    draft.research &&
    (!draft.researchAccounts.some(
      (account) => account.id === draft.researchAccount
    ) ||
      !draft.researchServices.length)
  )
    return formProblem(
      'Choose an eligible research account and at least one service.'
    );
  const checkedModels = nativeModels(draft.models);
  if (!checkedModels.ok) return checkedModels;
  const checkedAliases = parseAliases(
    draft.aliases,
    checkedModels.value,
    draft.modelRewriting
  );
  if (!checkedAliases.ok) return checkedAliases;
  const checkedPools = parseModelPools(
    draft.modelPools,
    checkedModels.value,
    checkedAliases.value,
    draft.modelRewriting
  );
  if (!checkedPools.ok) return checkedPools;
  const checkedPaid = validatePaidTargets(
    draft.paidParticipation,
    checkedModels.value,
    draft.paidTargets,
    draft.paidFallbackTargets,
    draft.recoveryAttempts
  );
  if (!checkedPaid.ok) return checkedPaid;
  return {
    ok: true,
    value: {
      paid_participation: draft.paidParticipation,
      paid_targets: checkedPaid.value.targets,
      paid_fallback_targets: checkedPaid.value.fallbackTargets,
      project_id: draft.projectId,
      slug: draft.slug,
      pool_id: draft.poolId,
      max_body_bytes: draft.maxBodyBytes ? Number(draft.maxBodyBytes) : null,
      models: checkedModels.value,
      aliases: checkedAliases.value,
      model_rewriting: draft.modelRewriting,
      model_pools: checkedPools.value,
      chat_to_codex: draft.chatToCodex,
      messages_to_codex: draft.messagesToCodex,
      codex_cli_identity: draft.codexCLIIdentity,
      chat_to_antigravity: draft.chatToAntigravity,
      initial_recovery_attempts: draft.recoveryAttempts,
      tools: draft.research
        ? {
            account_id: draft.researchAccount,
            services: [...draft.researchServices]
          }
        : null,
      enabled: draft.enabled
    }
  };
}
