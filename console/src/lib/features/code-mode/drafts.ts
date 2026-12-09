import {
  formProblem,
  required,
  validated,
  wholeNumber,
  type FieldErrors,
  type Validation
} from '#lib/editing/validation.js';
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

export type ResourceEditorProps<Current> = {
  current?: Current;
  projectId: string;
  allowed: boolean;
  onDraftChange: (dirty: boolean) => void;
  onBusyChange?: (busy: boolean) => void;
  onSaved: () => Promise<void>;
  onCancel: () => void;
};

export type AccountField = 'name' | 'providerId' | 'credentialId' | 'models' | 'maxConcurrency';

export type PoolField = 'name' | 'owner' | 'accountIds' | 'keyIds';

export type BudgetField = 'daily' | 'monthly';

export type RouteField =
  'slug' | 'poolId' | 'models' | 'maxBodyBytes' | 'aliases' | 'modelPools' | 'paidTargets' | 'researchAccount';

export type AliasRow = { readonly id: string; alias: string; target: string };

export type ModelPoolRow = { readonly id: string; publicModel: string; targets: string[] };

export const MODEL_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$/;

export function parseModelTokens(value: string): string[] {
  return value
    .split(/[\s,]+/)
    .map((item) => item.trim())
    .filter((model, index, list) => model !== '' && list.indexOf(model) === index);
}

export function isValidModelIdentifier(value: string): boolean {
  return MODEL_PATTERN.test(value);
}

export function showsExtraUsage(adapter: string | null | undefined): boolean {
  return adapter === 'kimi_code';
}

export function extraUsageValue(
  adapter: string | null | undefined,
  selected: string,
  recorded: boolean | null | undefined
): boolean | null {
  if (!showsExtraUsage(adapter)) return recorded ?? null;
  if (selected === '') return null;
  return selected === 'true';
}

export function nativeModels(value: string): Validation<string[], never> {
  const models = value.split(/[\s,]+/).filter(Boolean);
  if (
    !models.length ||
    models.length > 100 ||
    models.some((model) => !MODEL_PATTERN.test(model)) ||
    new Set(models).size !== models.length
  ) {
    return formProblem('Enter 1–100 unique native model identifiers, separated by spaces or commas.');
  }
  return { ok: true, value: models };
}

export function tokenLimit(value: string): Validation<number | null, never> {
  if (!value.trim()) return { ok: true, value: null };
  const error = wholeNumber(
    value,
    { min: 1 },
    'Token limits must be positive whole numbers no greater than 9007199254740991.'
  );
  return error ? formProblem(error) : { ok: true, value: Number(value) };
}

export function aliasesToRows(aliases: Readonly<Record<string, string>> | undefined): AliasRow[] {
  return Object.entries(aliases ?? {}).map(([alias, target], index) => ({ id: `alias-${index}`, alias, target }));
}

export function modelPoolsToRows(pools: Readonly<Record<string, readonly string[]>> | undefined): ModelPoolRow[] {
  return Object.entries(pools ?? {}).map(([publicModel, targets], index) => ({
    id: `pool-${index}`,
    publicModel,
    targets: [...targets]
  }));
}

export function validateAccount(draft: {
  projectId: string;
  name: string;
  providerId: string;
  credentialId: string;
  models: readonly string[];
  qwenTokenPlan: boolean;
  cycleAnchor: string;
  maxConcurrency: number | undefined;
  enabled: boolean;
  extraUsageAdapter: string | null;
  extraUsage: string;
  recordedExtraUsage: boolean | null | undefined;
}): Validation<CodeAccountWrite, AccountField> {
  const checkedModels = nativeModels(draft.models.join('\n'));
  const errors: FieldErrors<AccountField> = {
    name: required(draft.name.trim(), 'Enter an account name.'),
    providerId: required(draft.providerId, 'Choose or create a subscription connection.'),
    credentialId: required(draft.credentialId, 'Sign in or select an enrolled credential first.'),
    models: checkedModels.ok ? undefined : (checkedModels.formError ?? 'Enter 1–100 unique native model identifiers.'),
    maxConcurrency:
      draft.maxConcurrency != null &&
      (!Number.isInteger(draft.maxConcurrency) || draft.maxConcurrency < 1 || draft.maxConcurrency > 2147483647)
        ? 'Enter a whole number of at least 1, or leave blank.'
        : undefined
  };
  return validated(errors, () => ({
    project_id: draft.projectId,
    name: draft.name.trim(),
    provider_id: draft.providerId,
    credential_id: draft.credentialId,
    models: checkedModels.ok ? checkedModels.value : [],
    cycle_anchor: draft.qwenTokenPlan && draft.cycleAnchor ? draft.cycleAnchor : null,
    max_concurrency: draft.maxConcurrency ?? null,
    enabled: draft.enabled,
    extra_usage_enabled: extraUsageValue(draft.extraUsageAdapter, draft.extraUsage, draft.recordedExtraUsage)
  }));
}

export function validateBudget(draft: {
  projectId: string;
  routeId: string;
  keyId: string;
  daily: string;
  monthly: string;
  enabled: boolean;
}): Validation<CodeBudgetWrite, BudgetField> {
  const dailyTokens = tokenLimit(draft.daily);
  const monthlyTokens = tokenLimit(draft.monthly);
  const errors: FieldErrors<BudgetField> = {
    daily: dailyTokens.ok ? undefined : dailyTokens.formError,
    monthly: monthlyTokens.ok ? undefined : monthlyTokens.formError
  };
  if (dailyTokens.ok && monthlyTokens.ok && dailyTokens.value === null && monthlyTokens.value === null) {
    return {
      ok: false,
      fieldErrors: { daily: 'Set a daily or monthly token limit.', monthly: 'Set a daily or monthly token limit.' },
      formError: 'Set at least one daily or monthly token limit.'
    };
  }
  return validated(errors, () => ({
    project_id: draft.projectId,
    route_id: draft.routeId || null,
    api_key_id: draft.keyId || null,
    daily_tokens: dailyTokens.ok ? dailyTokens.value : null,
    monthly_tokens: monthlyTokens.ok ? monthlyTokens.value : null,
    enabled: draft.enabled
  }));
}

export function validatePool(draft: {
  projectId: string;
  name: string;
  kind: CodePool['kind'];
  owner: string;
  accountIds: readonly string[];
  accountWeights: Readonly<Record<string, number>>;
  keyIds: readonly string[];
}): Validation<CodePoolWrite, PoolField> {
  const errors: FieldErrors<PoolField> = {
    name: required(draft.name.trim(), 'Enter a pool name.'),
    owner: draft.kind === 'personal' && !draft.owner ? 'Choose a project member to own this personal pool.' : undefined,
    accountIds: draft.accountIds.length > 100 ? 'A pool accepts at most 100 accounts.' : undefined,
    keyIds: draft.keyIds.length > 100 ? 'A pool accepts at most 100 explicit keys.' : undefined
  };
  return validated(errors, () => ({
    project_id: draft.projectId,
    name: draft.name.trim(),
    kind: draft.kind,
    owner_user_id: draft.kind === 'personal' ? draft.owner : null,
    account_ids: [...draft.accountIds],
    account_weights: Object.fromEntries(
      draft.accountIds.map((id) => {
        const weight = draft.accountWeights[id];
        return [id, Number.isInteger(weight) && weight >= 1 ? weight : 1];
      })
    ),
    api_key_ids: [...draft.keyIds]
  }));
}

function resolveAliases(
  input: readonly AliasRow[],
  models: readonly string[],
  rewriting: boolean
): { value: Record<string, string>; error?: string } {
  const pairs: [string, string][] = input
    .filter((row) => row.alias.trim() || row.target.trim())
    .map((row) => [row.alias.trim(), row.target.trim()]);
  if (!pairs.length) return { value: {} };
  if (!rewriting) {
    return { value: {}, error: 'Enable model rewriting to publish aliases.' };
  }
  if (pairs.length > 100 || new Set(pairs.map(([alias]) => alias)).size !== pairs.length) {
    return { value: {}, error: 'Use up to 100 unique alias names.' };
  }
  const invalid = pairs.some(
    ([alias, target]) =>
      !alias || !target || !MODEL_PATTERN.test(alias) || models.includes(alias) || !models.includes(target)
  );
  if (invalid) {
    return {
      value: {},
      error: 'Each alias must be a valid unique name pointing to one of this route’s native models.'
    };
  }
  return { value: Object.fromEntries(pairs) };
}

function resolveModelPools(
  input: readonly ModelPoolRow[],
  models: readonly string[],
  aliases: Readonly<Record<string, string>>,
  rewriting: boolean
): { value: Record<string, string[]>; error?: string } {
  const entries: [string, string[]][] = input
    .filter((row) => row.publicModel.trim() || row.targets.length > 0)
    .map((row) => [row.publicModel.trim(), row.targets.map((item) => item.trim()).filter(Boolean)]);
  if (!entries.length) return { value: {} };
  if (!rewriting) {
    return { value: {}, error: 'Enable model rewriting to publish recovery model pools.' };
  }
  const valid =
    entries.length <= 100 &&
    new Set(entries.map(([name]) => name)).size === entries.length &&
    entries.every(([publicName, targets]) => {
      const primary = models.includes(publicName) ? publicName : aliases[publicName];
      return (
        !!primary &&
        targets.length >= 2 &&
        targets.length <= 100 &&
        targets[0] === primary &&
        new Set(targets).size === targets.length &&
        targets.every((target) => models.includes(target))
      );
    });
  if (!valid) {
    return {
      value: {},
      error: 'Each recovery pool needs at least two distinct listed models, starting with the model’s primary target.'
    };
  }
  return { value: Object.fromEntries(entries) };
}

type PaidTargets = NonNullable<CodeRouteWrite['paid_targets']>;

function resolvePaidTargets(
  paidParticipation: boolean,
  routeModels: readonly string[],
  paidTargets: PaidTargets,
  paidFallbackTargets: PaidTargets,
  recoveryAttempts: number
): { targets: PaidTargets; fallbackTargets: PaidTargets; error?: string } {
  const pick = (values: PaidTargets): PaidTargets =>
    paidParticipation
      ? Object.fromEntries(routeModels.flatMap((model) => (values[model]?.provider_id ? [[model, values[model]]] : [])))
      : {};
  const targets = pick(paidTargets);
  const fallbackTargets = pick(paidFallbackTargets);
  if (Object.values({ ...targets, ...fallbackTargets }).some((target) => !target.slot_id)) {
    return { targets, fallbackTargets, error: 'Choose a credential slot for every paid API target.' };
  }
  if (Object.keys(fallbackTargets).length && !recoveryAttempts) {
    return {
      targets,
      fallbackTargets,
      error: 'Set recovery attempts to 1 or 2 before selecting paid fallback targets.'
    };
  }
  if (Object.keys(fallbackTargets).some((model) => !!targets[model])) {
    return {
      targets,
      fallbackTargets,
      error: 'Choose either direct paid selection or subscription-first fallback for each native model.'
    };
  }
  return { targets, fallbackTargets };
}

export function validateRoute(draft: {
  projectId: string;
  slug: string;
  poolId: string;
  maxBodyBytes: string;
  models: readonly string[];
  paidParticipation: boolean;
  paidTargets: PaidTargets;
  paidFallbackTargets: PaidTargets;
  enabled: boolean;
  modelRewriting: boolean;
  aliases: readonly AliasRow[];
  modelPools: readonly ModelPoolRow[];
  recoveryAttempts: number;
  chatToCodex: boolean;
  messagesToCodex: boolean;
  codexCLIIdentity: boolean;
  chatToAntigravity: boolean;
  research: boolean;
  researchAccount: string;
  researchAccounts: readonly CodeAccount[];
  researchServices: readonly CodeResearchService[];
}): Validation<CodeRouteWrite, RouteField> {
  const checkedModels = nativeModels(draft.models.join('\n'));
  const modelList = checkedModels.ok ? checkedModels.value : [];
  const checkedAliases = resolveAliases(draft.aliases, modelList, draft.modelRewriting);
  const checkedPools = resolveModelPools(draft.modelPools, modelList, checkedAliases.value, draft.modelRewriting);
  const checkedPaid = resolvePaidTargets(
    draft.paidParticipation,
    modelList,
    draft.paidTargets,
    draft.paidFallbackTargets,
    draft.recoveryAttempts
  );
  const researchInvalid =
    draft.research &&
    (!draft.researchAccounts.some((account) => account.id === draft.researchAccount) || !draft.researchServices.length);

  const errors: FieldErrors<RouteField> = {
    slug: validRouteSlug(draft.slug)
      ? undefined
      : 'Use 1–100 lowercase letters, numbers, dots, underscores or hyphens, starting with a letter or number.',
    poolId: required(draft.poolId, 'Choose an account pool.'),
    models: checkedModels.ok ? undefined : (checkedModels.formError ?? 'Add at least one native model identifier.'),
    maxBodyBytes: draft.maxBodyBytes
      ? wholeNumber(
          draft.maxBodyBytes,
          { min: 1, max: 1073741824 },
          'Enter a limit from 1 to 1073741824 bytes, or leave blank.'
        )
      : undefined,
    aliases: checkedAliases.error,
    modelPools: checkedPools.error,
    paidTargets: checkedPaid.error,
    researchAccount: researchInvalid ? 'Choose an eligible Z.ai account and at least one research service.' : undefined
  };

  return validated(errors, () => ({
    paid_participation: draft.paidParticipation,
    paid_targets: checkedPaid.targets,
    paid_fallback_targets: checkedPaid.fallbackTargets,
    project_id: draft.projectId,
    slug: draft.slug,
    pool_id: draft.poolId,
    max_body_bytes: draft.maxBodyBytes ? Number(draft.maxBodyBytes) : null,
    models: modelList,
    aliases: checkedAliases.value,
    model_rewriting: draft.modelRewriting,
    model_pools: checkedPools.value,
    chat_to_codex: draft.chatToCodex,
    messages_to_codex: draft.messagesToCodex,
    codex_cli_identity: draft.codexCLIIdentity,
    chat_to_antigravity: draft.chatToAntigravity,
    initial_recovery_attempts: draft.recoveryAttempts,
    tools: draft.research ? { account_id: draft.researchAccount, services: [...draft.researchServices] } : null,
    enabled: draft.enabled
  }));
}
