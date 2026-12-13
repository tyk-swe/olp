import { required, validated, wholeNumber, type FieldErrors, type Validation } from '#lib/editing/validation.js';
import { validRouteSlug } from '#lib/routeIdentity.js';
import type { CodeAccount, CodeResearchService, CodeRouteWrite } from '#lib/features/code-mode/api.js';

import { MODEL_PATTERN, nativeModels } from '#lib/features/code-mode/drafts.js';

export type RouteField =
  'slug' | 'poolId' | 'models' | 'maxBodyBytes' | 'aliases' | 'modelPools' | 'paidTargets' | 'researchAccount';

export type AliasRow = { readonly id: string; alias: string; target: string };

export type ModelPoolRow = { readonly id: string; publicModel: string; targets: string[] };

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
  codexCLIIdentity: boolean;
  translation: boolean;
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

  const slug = draft.slug.trim();
  const maxBodyBytes = draft.maxBodyBytes.trim();
  const errors: FieldErrors<RouteField> = {
    slug: validRouteSlug(slug)
      ? undefined
      : 'Use 1–128 letters, digits, dots, underscores, colons, @, or hyphens, starting with a letter or number.',
    poolId: required(draft.poolId, 'Choose an account pool.'),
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
    pool_id: draft.poolId,
    max_body_bytes: maxBodyBytes ? Number(maxBodyBytes) : null,
    models: modelList,
    aliases: checkedAliases.value,
    model_rewriting: draft.modelRewriting,
    model_pools: checkedPools.value,
    codex_cli_identity: draft.codexCLIIdentity,
    translation: draft.translation,
    initial_recovery_attempts: draft.recoveryAttempts,
    tools: draft.research ? { account_id: draft.researchAccount, services: [...draft.researchServices] } : null,
    enabled: draft.enabled
  }));
}
