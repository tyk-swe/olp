import {
  formProblem,
  required,
  validated,
  wholeNumber,
  type FieldErrors,
  type Validation
} from '#lib/editing/validation.js';
import type { CodeAccountWrite, CodeBudgetWrite, CodePool, CodePoolWrite } from '#lib/features/code-mode/api.js';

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

export type PoolField = 'name' | 'owner' | 'accountIds' | 'keyIds' | `weight:${string}`;

export type BudgetField = 'daily' | 'monthly';

export const MODEL_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._:/@[\]-]{0,199}$/;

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
  const trimmed = value.trim();
  if (!trimmed) return { ok: true, value: null };
  const error = wholeNumber(
    trimmed,
    { min: 1 },
    'Token limits must be positive whole numbers no greater than 9007199254740991.'
  );
  return error ? formProblem(error) : { ok: true, value: Number(trimmed) };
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

type PoolSettings = {
  projectId: string;
  name: string;
  kind: CodePool['kind'];
  owner: string;
  keyIds: readonly string[];
};

export function validatePoolSettings(
  draft: PoolSettings
): Validation<Omit<CodePoolWrite, 'account_ids' | 'account_weights'>, PoolField> {
  const errors: FieldErrors<PoolField> = {
    name: required(draft.name.trim(), 'Enter a pool name.'),
    owner: draft.kind === 'personal' && !draft.owner ? 'Choose a project member to own this personal pool.' : undefined,
    keyIds: draft.keyIds.length > 100 ? 'A pool accepts at most 100 explicit keys.' : undefined
  };
  return validated(errors, () => ({
    project_id: draft.projectId,
    name: draft.name.trim(),
    kind: draft.kind,
    owner_user_id: draft.kind === 'personal' ? draft.owner : null,
    api_key_ids: [...draft.keyIds]
  }));
}

export function validatePool(
  draft: PoolSettings & { accountIds: readonly string[]; accountWeights: Readonly<Record<string, number>> }
): Validation<CodePoolWrite, PoolField> {
  const settings = validatePoolSettings(draft);
  const weights = draft.accountIds.map((id) => [id, draft.accountWeights[id] ?? 1] as const);
  const errors: FieldErrors<PoolField> = {
    ...Object.fromEntries(
      weights
        .filter(([, weight]) => !Number.isInteger(weight) || weight < 1 || weight > 2147483647)
        .map(([id]) => [`weight:${id}`, 'Enter a whole number from 1 to 2147483647.'])
    ),
    accountIds: draft.accountIds.length > 100 ? 'A pool accepts at most 100 accounts.' : undefined
  };
  if (!settings.ok) return { ...settings, fieldErrors: { ...settings.fieldErrors, ...errors } };
  return validated(errors, () => ({
    ...settings.value,
    account_ids: [...draft.accountIds],
    account_weights: Object.fromEntries(weights)
  }));
}
