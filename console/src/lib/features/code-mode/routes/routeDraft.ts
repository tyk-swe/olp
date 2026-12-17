import {
  formProblem,
  required,
  validated,
  wholeNumber,
  type FieldErrors,
  type Validation
} from '#lib/editing/validation.js';
import { validRouteSlug } from '#lib/routeIdentity.js';
import { CODE_RESEARCH_SERVICES } from '#lib/management/enums.js';
import type { CodeAccount, CodeResearchService, CodeRoute, CodeRouteWrite } from '#lib/features/code-mode/api.js';

import { runnerProtocol, type PaidTargetOption } from '../presentation.js';
import { MODEL_PATTERN, nativeModels } from '#lib/features/code-mode/drafts.js';

export type RouteField =
  'slug' | 'poolId' | 'models' | 'maxBodyBytes' | 'aliases' | 'modelPools' | 'paidTargets' | 'researchAccount';

export type AliasRow = { readonly id: string; alias: string; target: string };

export type ModelPoolRow = { readonly id: string; publicModel: string; targets: string[] };

export type RouteDraft = {
  slug: string;
  poolId: string;
  maxBodyBytes: string;
  models: string[];
  paidParticipation: boolean;
  paidTargets: PaidTargets;
  paidFallbackTargets: PaidTargets;
  enabled: boolean;
  modelRewriting: boolean;
  aliases: AliasRow[];
  modelPools: ModelPoolRow[];
  recoveryAttempts: number;
  translation: boolean;
  codexCLIIdentity: boolean;
  research: boolean;
  researchAccount: string;
  researchServices: CodeResearchService[];
};

const researchServiceLabels: Record<CodeResearchService, string> = {
  search: 'Search',
  reader: 'Web reader',
  zread: 'Repository research'
};

export const researchServiceOptions = Object.entries(researchServiceLabels).map(([id, label]) => ({ id, label }));

export const routeServerFields: Readonly<Record<string, RouteField>> = {
  slug: 'slug',
  pool_id: 'poolId',
  models: 'models',
  max_body_bytes: 'maxBodyBytes',
  aliases: 'aliases',
  model_pools: 'modelPools',
  paid_targets: 'paidTargets',
  paid_fallback_targets: 'paidTargets',
  tools: 'researchAccount'
};

export function initialRouteDraft(current: CodeRoute | undefined, defaultPaid = false): RouteDraft {
  return {
    slug: current?.slug ?? '',
    poolId: current?.pool_id ?? '',
    maxBodyBytes: current?.max_body_bytes?.toString() ?? '',
    models: [...(current?.models ?? [])],
    paidParticipation: current?.paid_participation ?? defaultPaid,
    paidTargets: current?.paid_targets ?? {},
    paidFallbackTargets: current?.paid_fallback_targets ?? {},
    enabled: current?.enabled ?? true,
    modelRewriting: current?.model_rewriting ?? false,
    aliases: aliasesToRows(current?.aliases),
    modelPools: modelPoolsToRows(current?.model_pools),
    recoveryAttempts: current?.initial_recovery_attempts ?? 0,
    translation: current?.translation ?? false,
    codexCLIIdentity: current?.codex_cli_identity ?? false,
    research: !!current?.tools,
    researchAccount: current?.tools?.account_id ?? '',
    researchServices: current?.tools?.services ?? [...CODE_RESEARCH_SERVICES]
  };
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

function resolveAliases(
  input: readonly AliasRow[],
  models: readonly string[]
): { value: Record<string, string>; error?: string } {
  const pairs: [string, string][] = input
    .filter((row) => row.alias.trim() || row.target.trim())
    .map((row) => [row.alias.trim(), row.target.trim()]);
  if (!pairs.length) return { value: {} };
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
  aliases: Readonly<Record<string, string>>
): { value: Record<string, string[]>; error?: string } {
  const entries: [string, string[]][] = input
    .filter((row) => row.publicModel.trim() || row.targets.length > 0)
    .map((row) => [row.publicModel.trim(), row.targets.map((item) => item.trim()).filter(Boolean)]);
  if (!entries.length) return { value: {} };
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

export type PaidTargets = NonNullable<CodeRouteWrite['paid_targets']>;

export const translationError = 'Enable protocol translation to publish this Google Gemini route.';

export function needsGeminiTranslation(
  accounts: readonly CodeAccount[],
  models: readonly string[],
  paid: PaidTargets = {}
) {
  const included = accounts.filter((account) => account.enabled && account.runner?.billing !== 'metered');
  const native = new Set(
    included.filter((account) => runnerProtocol(account.adapter) !== 'gemini').flatMap((account) => account.models)
  );
  return included.some(
    (account) =>
      runnerProtocol(account.adapter) === 'gemini' &&
      account.models.some((model) => models.includes(model) && !paid[model]?.provider_id && !native.has(model))
  );
}

export function paidProvidersForModel(providers: readonly PaidTargetOption[], model: string) {
  return providers.flatMap((provider) => {
    const slots = provider.slots.filter((slot) => !slot.allowed_models.length || slot.allowed_models.includes(model));
    return slots.length ? [{ ...provider, slots }] : [];
  });
}

type PaidRouting = {
  paidParticipation: boolean;
  paidTargets: PaidTargets;
  paidFallbackTargets: PaidTargets;
  recoveryAttempts: number;
  runners?: readonly CodeAccount[];
  providers?: readonly PaidTargetOption[];
};

function resolvePaidTargets(
  { paidParticipation, paidTargets, paidFallbackTargets, runners = [], providers = [] }: PaidRouting,
  routeModels: readonly string[]
): { targets: PaidTargets; fallbackTargets: PaidTargets; error?: string } {
  const pick = (values: PaidTargets): PaidTargets =>
    paidParticipation
      ? Object.fromEntries(
          routeModels.flatMap((model) =>
            values[model]?.provider_id || values[model]?.runner_id ? [[model, values[model]]] : []
          )
        )
      : {};
  const targets = pick(paidTargets);
  const fallbackTargets = pick(paidFallbackTargets);
  if (Object.keys(fallbackTargets).some((model) => !!targets[model])) {
    return {
      targets,
      fallbackTargets,
      error: 'Choose either direct paid selection or subscription-first fallback for each native model.'
    };
  }
  for (const [model, target] of [...Object.entries(targets), ...Object.entries(fallbackTargets)]) {
    const provider = paidProvidersForModel(providers, model).find((item) => item.id === target.provider_id);
    if (!provider?.slots.some((slot) => slot.id === target.slot_id)) {
      return { targets, fallbackTargets, error: `Choose an active provider and enabled credential slot for ${model}.` };
    }
    if (
      target.runner_id !== undefined &&
      !runners.some((runner) => runner.id === target.runner_id && runner.models.includes(model))
    ) {
      return {
        targets,
        fallbackTargets,
        error: `Choose an available metered runner for ${model} or explicitly use the provider directly.`
      };
    }
  }
  return { targets, fallbackTargets };
}

type RouteSettings = PaidRouting & {
  requiresTranslation?: boolean;
  projectId: string;
  slug: string;
  maxBodyBytes: string;
  models: readonly string[];
  enabled: boolean;
  modelRewriting: boolean;
  aliases: readonly AliasRow[];
  modelPools: readonly ModelPoolRow[];
  codexCLIIdentity: boolean;
  translation: boolean;
  research: boolean;
  researchAccount: string;
  researchAccounts: readonly CodeAccount[];
  researchServices: readonly CodeResearchService[];
};

export function validateRoute(draft: RouteSettings & { poolId: string }): Validation<CodeRouteWrite, RouteField> {
  const settings = validateRouteSettings(draft);
  if (!settings.ok && settings.formError) return settings;
  const poolId = required(draft.poolId, 'Choose an account pool.');
  if (!settings.ok) return { ...settings, fieldErrors: { ...settings.fieldErrors, poolId } };
  if (poolId) return { ok: false, fieldErrors: { poolId } };
  return { ok: true, value: { ...settings.value, pool_id: draft.poolId } };
}

export function validateRouteSettings(draft: RouteSettings): Validation<Omit<CodeRouteWrite, 'pool_id'>, RouteField> {
  if (draft.requiresTranslation) return formProblem(translationError);
  const checkedModels = nativeModels(draft.models.join('\n'));
  const modelList = checkedModels.ok ? checkedModels.value : [];
  const checkedAliases = resolveAliases(draft.aliases, modelList);
  const checkedPools = resolveModelPools(draft.modelPools, modelList, checkedAliases.value);
  const checkedPaid = resolvePaidTargets(draft, modelList);
  const researchInvalid =
    draft.research &&
    (!draft.researchAccounts.some((account) => account.id === draft.researchAccount) || !draft.researchServices.length);

  const slug = draft.slug.trim();
  const maxBodyBytes = draft.maxBodyBytes.trim();
  const errors: FieldErrors<RouteField> = {
    slug: validRouteSlug(slug)
      ? undefined
      : 'Use 1–256 letters, digits, slashes, dots, underscores, colons, @, or hyphens, starting with a letter or number.',
    models: checkedModels.ok ? undefined : (checkedModels.formError ?? 'Add at least one native model identifier.'),
    maxBodyBytes: maxBodyBytes
      ? wholeNumber(
          maxBodyBytes,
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
    slug,
    max_body_bytes: maxBodyBytes ? Number(maxBodyBytes) : null,
    models: modelList,
    aliases: checkedAliases.value,
    model_rewriting:
      draft.modelRewriting ||
      Object.keys(checkedAliases.value).length > 0 ||
      Object.keys(checkedPools.value).length > 0,
    model_pools: checkedPools.value,
    codex_cli_identity: draft.codexCLIIdentity,
    translation: draft.translation,
    initial_recovery_attempts:
      draft.recoveryAttempts ||
      (Object.keys(checkedPaid.fallbackTargets).length || Object.keys(checkedPools.value).length ? 1 : 0),
    tools: draft.research ? { account_id: draft.researchAccount, services: [...draft.researchServices] } : null,
    enabled: draft.enabled
  }));
}
