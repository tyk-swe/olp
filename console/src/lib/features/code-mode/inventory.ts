import type { ApiKey } from '#lib/domain/api-keys/api.js';
import type { ProjectMember } from '#lib/domain/projects/api.js';
import {
  listCredentialSlots,
  listProviders,
  type ProviderSummary,
  type ProviderProfile
} from '#lib/domain/providers/api.js';
import type { CodeAccount, CodePool, CodeRoute } from '#lib/features/code-mode/api.js';

type SubscriptionProfileMeta = {
  readonly profileId: string;
  readonly adapter: CodeRoute['adapters'][number];
  readonly label: string;
  readonly defaultSlug: string;
  readonly starterModels: readonly string[];
  readonly modelHint?: string;
};

const zaiModels = ['glm-5.4', 'glm-5.3', 'glm-5'] as const;
const minimaxModels = ['MiniMax-M4', 'MiniMax-M3', 'MiniMax-M2.7'] as const;
const kimiModels = ['kimi-k2.7-code', 'kimi-k3.1-pro', 'kimi-k2.6'] as const;
const qwenModels = ['qwen3.8-max', 'qwen3.8-flash', 'qwen4-max'] as const;
const SUBSCRIPTION_PROFILES: readonly SubscriptionProfileMeta[] = [
  {
    profileId: 'codex-subscription',
    adapter: 'codex',
    starterModels: ['gpt-5.4', 'gpt-5.4-mini', 'gpt-5.3-codex', 'gpt-6.3-astra'],
    label: 'Codex',
    defaultSlug: 'codex-coding'
  },
  {
    profileId: 'claude-subscription',
    adapter: 'claude',
    starterModels: ['claude-sonnet-4-6', 'claude-opus-4-7', 'claude-haiku-4-5-20251001'],
    label: 'Claude',
    defaultSlug: 'claude-coding'
  },
  {
    profileId: 'opencode-go',
    adapter: 'opencode_go',
    starterModels: ['glm-5.4', 'MiniMax-M4', 'kimi-k2.7-code', 'qwen3.8-max'],
    label: 'OpenCode Go',
    defaultSlug: 'opencode-go',
    modelHint:
      'MiniMax and Qwen models use Anthropic Messages; GPT and Grok use Responses; others use Chat Completions.'
  },
  {
    profileId: 'opendesign-go',
    adapter: 'opendesign_go',
    starterModels: ['deepseek-v4.1-flash', 'claude-haiku-5.5', 'gpt-6-luna', 'kimi-k2.7-code', 'glm-5.4'],
    label: 'OpenDesign Go',
    defaultSlug: 'opendesign-go',
    modelHint: 'All models use Chat Completions for OpenCode, Messages for Claude Code, and Responses for Codex CLI.'
  },
  {
    profileId: 'zai-coding-plan',
    adapter: 'zai_coding',
    starterModels: zaiModels,
    label: 'GLM Coding Plan (Z.ai)',
    defaultSlug: 'glm-coding'
  },
  {
    profileId: 'bigmodel-coding-plan',
    adapter: 'zai_coding',
    starterModels: zaiModels,
    label: 'GLM Coding Plan (BigModel)',
    defaultSlug: 'glm-coding'
  },
  {
    profileId: 'minimax-plan',
    adapter: 'minimax_plan',
    starterModels: minimaxModels,
    label: 'MiniMax M Plan',
    defaultSlug: 'minimax-coding'
  },
  {
    profileId: 'minimax-plan-cn',
    adapter: 'minimax_plan',
    starterModels: minimaxModels,
    label: 'MiniMax M Plan (China)',
    defaultSlug: 'minimax-coding'
  },
  {
    profileId: 'kimi-code',
    adapter: 'kimi_code',
    starterModels: kimiModels,
    label: 'Kimi Code',
    defaultSlug: 'kimi-coding'
  },
  {
    profileId: 'kimi-code-cn',
    adapter: 'kimi_code',
    starterModels: kimiModels,
    label: 'Kimi Code (China)',
    defaultSlug: 'kimi-coding'
  },
  {
    profileId: 'qwen-token-plan',
    adapter: 'qwen_token_plan',
    starterModels: qwenModels,
    label: 'Qwen Token Plan',
    defaultSlug: 'qwen-coding'
  },
  {
    profileId: 'qwen-token-plan-cn',
    adapter: 'qwen_token_plan',
    starterModels: qwenModels,
    label: 'Qwen Token Plan (China)',
    defaultSlug: 'qwen-coding'
  },
  {
    profileId: 'antigravity-subscription',
    adapter: 'antigravity',
    starterModels: ['gemini-4-neon', 'gemini-4-carbon', 'gemini-3.8-flash'],
    label: 'Antigravity',
    defaultSlug: 'antigravity-coding',
    modelHint: 'Antigravity serves Gemini model IDs starting with gemini-.'
  }
];

const profileMetaById = new Map<string, SubscriptionProfileMeta>(
  SUBSCRIPTION_PROFILES.map((meta) => [meta.profileId, meta])
);

export function subscriptionProfileMeta(profileId: string | null | undefined): SubscriptionProfileMeta | undefined {
  return profileId ? profileMetaById.get(profileId) : undefined;
}

function isCodeSubscriptionProfile(profile: Pick<ProviderProfile, 'kind' | 'id'>): boolean {
  return profile.kind === 'plugin' && profileMetaById.has(profile.id);
}

export function subscriptionPluginProviders(
  providers: readonly ProviderSummary[],
  projectId: string
): ProviderSummary[] {
  return providers.filter((provider) => provider.project_id === projectId && provider.kind === 'plugin');
}

export function codeSubscriptionProfiles(profiles: readonly ProviderProfile[]): ProviderProfile[] {
  return profiles.filter(isCodeSubscriptionProfile);
}

export type CodeDirectory = {
  readonly accounts: ReadonlyMap<string, CodeAccount>;
  readonly pools: ReadonlyMap<string, CodePool>;
  readonly routes: ReadonlyMap<string, CodeRoute>;
  readonly providers: ReadonlyMap<string, string>;
  readonly keys: ReadonlyMap<string, string>;
  readonly members: ReadonlyMap<string, string>;
};

export function buildCodeDirectory(parts: {
  accounts?: readonly CodeAccount[];
  pools?: readonly CodePool[];
  routes?: readonly CodeRoute[];
  providers?: readonly ProviderSummary[];
  keys?: readonly ApiKey[];
  members?: readonly ProjectMember[];
  currentUser?: { id: string; email: string } | null;
}): CodeDirectory {
  const memberEntries: [string, string][] = [
    ...(parts.currentUser ? ([[parts.currentUser.id, parts.currentUser.email]] as [string, string][]) : []),
    ...(parts.members ?? []).map((item): [string, string] => [item.user_id, item.email])
  ];
  return {
    accounts: new Map((parts.accounts ?? []).map((item) => [item.id, item])),
    pools: new Map((parts.pools ?? []).map((item) => [item.id, item])),
    routes: new Map((parts.routes ?? []).map((item) => [item.id, item])),
    providers: new Map((parts.providers ?? []).map((item) => [item.id, item.name])),
    keys: new Map((parts.keys ?? []).map((item) => [item.id, item.name])),
    members: new Map(memberEntries)
  };
}

export function shortId(id: string): string {
  return id.length > 12 ? `${id.slice(0, 8)}…` : id;
}

export function poolAccounts(pool: CodePool | undefined, accounts: readonly CodeAccount[]): CodeAccount[] {
  if (!pool) return [];
  const assigned = new Set(pool.account_ids);
  return accounts.flatMap((account) => {
    if (!assigned.has(account.id)) return [];
    if (!isRunnerAccount(account) || !pool.runner_models) return [account];
    const approved = new Set(pool.runner_models[account.id]);
    const models = account.models.filter((model) => approved.has(model));
    return models.length ? [{ ...account, models }] : [];
  });
}

export function poolModels(pool: CodePool | undefined, accounts: readonly CodeAccount[]): string[] {
  const included = poolAccounts(pool, accounts).filter((account) => account.runner?.billing !== 'metered');
  return [...new Set(included.flatMap((account) => account.models))];
}

export function isRunnerAccount(account: CodeAccount): account is CodeAccount & { credential_id: null } {
  return account.credential_id === null;
}

export function usesPairedRunner(
  accounts: readonly CodeAccount[],
  models: readonly string[],
  direct: CodeRoute['paid_targets'] = {},
  fallback: CodeRoute['paid_fallback_targets'] = {}
) {
  return accounts.some(
    ({ id, enabled, runner, models: available }) =>
      enabled &&
      runner?.placement === 'paired' &&
      models.some(
        (model) =>
          available.includes(model) &&
          (runner.billing === 'included'
            ? !direct[model]?.provider_id
            : direct[model]?.runner_id === id || fallback[model]?.runner_id === id)
      )
  );
}

export function hasPairedRunnerAccount(accountIds: readonly string[], accounts: readonly CodeAccount[]): boolean {
  return accounts.some((account) => account.runner?.placement === 'paired' && accountIds.includes(account.id));
}

export function poolAdapters(pool: CodePool | undefined, accounts: readonly CodeAccount[]): string[] {
  const adapters = poolAccounts(pool, accounts).flatMap((account) =>
    account.adapter && account.runner?.billing !== 'metered' ? [account.adapter] : []
  );
  return [...new Set(adapters)];
}

export function suggestedAdapterModels(
  accounts: readonly CodeAccount[],
  adapter: string | null | undefined,
  excludeAccountId?: string
): string[] {
  if (!adapter) return [];
  const siblings = accounts
    .filter(
      (account) =>
        account.runner?.billing !== 'metered' && account.id !== excludeAccountId && account.adapter === adapter
    )
    .flatMap((account) => account.models);
  const starters = SUBSCRIPTION_PROFILES.find((profile) => profile.adapter === adapter)?.starterModels ?? [];
  return [...new Set([...siblings, ...starters])];
}

export function readStoredGatewayURL(): string {
  const fallback = globalThis.location?.origin ?? '';
  try {
    const stored = globalThis.localStorage?.getItem('olp-code-gateway-url');
    return stored?.trim() || fallback;
  } catch {
    return fallback;
  }
}

export function saveStoredGatewayURL(value: string): void {
  try {
    const trimmed = value.trim();
    if (!trimmed || trimmed === globalThis.location?.origin) {
      globalThis.localStorage?.removeItem('olp-code-gateway-url');
    } else {
      globalThis.localStorage?.setItem('olp-code-gateway-url', trimmed);
    }
  } catch {
    // Ignore storage unavailability in restricted browser contexts.
  }
}

export async function fetchPaidRouteProviders(projectId: string, signal?: AbortSignal) {
  const eligible = (await listProviders(signal)).filter(
    (provider) => provider.project_id === projectId && provider.state === 'active' && provider.kind !== 'plugin'
  );
  return Promise.all(
    eligible.map(async (provider) => ({
      id: provider.id,
      name: provider.name,
      slots: (await listCredentialSlots(provider.id, signal)).items.filter(
        (slot) => slot.enabled && slot.credential_version_id
      )
    }))
  );
}

export async function readTextFile(file: File): Promise<{ ok: true; text: string } | { ok: false; error: string }> {
  try {
    return { ok: true, text: await file.text() };
  } catch {
    return { ok: false, error: 'Could not read the selected file.' };
  }
}
