import { isRunnerAccount } from './inventory.js';
import type { components } from '#lib/management/schema.js';
import type { CredentialSlot } from '#lib/domain/providers/api.js';
import type {
  CodeAccount,
  CodeAllowanceWindow,
  CodeBudget,
  CodeClientConfiguration,
  CodePool,
  CodeRoute
} from '#lib/features/code-mode/api.js';
import { errorMessage, fieldIssues, isEtagMismatch } from '#lib/management/http.js';
import type { StatusTone } from '#lib/components/StatusBadge.svelte';
import { formatDate, formatInteger, stateTitle } from '#lib/format.js';

export type PaidTargetOption = {
  id: string;
  name: string;
  slots: Pick<CredentialSlot, 'id' | 'name' | 'allowed_models'>[];
};

export const poolKindLabels: Record<CodePool['kind'], string> = { personal: 'Personal', shared: 'Shared' };

export type CodeEditing =
  | { kind: 'accounts'; current?: CodeAccount }
  | { kind: 'pools'; current?: CodePool }
  | { kind: 'routes'; current?: CodeRoute; paid?: boolean }
  | { kind: 'budgets'; current?: CodeBudget };

const adapterLabels: Record<string, string> = {
  codex: 'Codex',
  claude: 'Claude',
  antigravity: 'Antigravity',
  opencode_go: 'OpenCode Go',
  opendesign_go: 'OpenDesign Go',
  zai_coding: 'GLM Coding Plan',
  minimax_plan: 'MiniMax M Plan',
  kimi_code: 'Kimi Code',
  qwen_token_plan: 'Qwen Token Plan'
} satisfies Partial<Record<CodeRoute['adapters'][number], string>>;

export const protocolLabels: Readonly<Record<string, string>> = {
  gemini: 'Google Gemini',
  chat: 'Chat Completions',
  messages: 'Messages',
  responses: 'Responses'
} satisfies Record<components['schemas']['CodePluginProtocol'], string>;

export function runnerProtocol(adapter: string | null | undefined) {
  return /^magpie-([a-z]+)-[0-9a-f]{32}$/.exec(adapter ?? '')?.[1];
}

export function adapterLabel(adapter: string | null | undefined): string {
  if (!adapter) return 'No adapter';
  const protocol = runnerProtocol(adapter);
  return protocol && Object.hasOwn(protocolLabels, protocol)
    ? `Plugin runner · ${protocolLabels[protocol]}`
    : (adapterLabels[adapter] ?? adapter);
}

export function runnerSummary(runner: NonNullable<CodeAccount['runner']>): string {
  return [
    runner.provider,
    stateTitle(runner.placement),
    stateTitle(runner.billing),
    runner.online ? 'Online' : 'Offline'
  ].join(' · ');
}

export const pairedRunnerWarning =
  'The owner of a paired computer can see prompts, code, tool results and replies, even with protocol translation. Only use paired computers whose owners you trust.';

export function extraUsageLabel(value: boolean | null | undefined): string {
  if (value == null) return 'Not recorded';
  return value ? 'On, paid fallback beyond included quota' : 'Off';
}

export function extraUsageAdapterFor(
  initialAdapter: string | null | undefined,
  creating: boolean,
  profileId: string | null | undefined
): string | null {
  if (!creating) return initialAdapter ?? null;
  if (profileId === 'kimi-code' || profileId === 'kimi-code-cn') {
    return 'kimi_code';
  }
  return null;
}

export function providerProfilePending(creating: boolean, providerId: string, providerLoaded: boolean): boolean {
  return creating && providerId !== '' && !providerLoaded;
}

const servingHealthLabels: Record<CodeAccount['health'], string> = {
  unknown: 'Unknown',
  healthy: 'Healthy',
  unavailable: 'Temporary upstream failure',
  quota_limited: 'Provider rate or quota limit',
  deactivated: 'Account deactivated'
};

export function servingHealthLabel(health: CodeAccount['health']): string {
  return servingHealthLabels[health];
}

type CodeCooldown = NonNullable<CodeAccount['cooldowns']>[number];

const cooldownClassLabels: Record<CodeCooldown['class'], string> = {
  quota: 'Quota',
  entitlement: 'Entitlement',
  rate: 'Rate limit',
  capacity: 'Capacity',
  concurrency: 'Concurrency'
};

function cooldownClassLabel(cooldownClass: CodeCooldown['class']): string {
  return cooldownClassLabels[cooldownClass];
}

export function cooldownSummary(cooldown: CodeCooldown): string {
  return `${cooldownClassLabel(cooldown.class)} · ${cooldown.model ?? 'All models'}`;
}

export const clientLabels: Record<string, string> = {
  codex: 'Codex CLI',
  'claude-code': 'Claude Code',
  opencode: 'OpenCode',
  'kimi-code-cli': 'Kimi Code CLI',
  'qwen-code': 'Qwen Code',
  pi: 'Pi'
} satisfies Record<CodeClientConfiguration['client'], string>;

export function clientLabel(client: string): string {
  return clientLabels[client] ?? client;
}

export function tokenCount(value: number | null | undefined): string {
  return value == null ? 'Unknown' : formatInteger(value);
}

export function allowanceWindowSummary(window: CodeAllowanceWindow): string {
  if (window.unit === 'percent') {
    return `${window.used_percent}% used · ${window.remaining_percent}% remaining`;
  }
  const used = window.used_value == null ? 'Unknown' : `${window.used_value} ${window.unit}`;
  const remaining = window.remaining_value == null ? 'Unknown' : `${window.remaining_value} ${window.unit}`;
  return `${used} used · ${remaining} remaining`;
}

export function allowanceEvidenceLabel(evidence: CodeAllowanceWindow['evidence']): string {
  return evidence === 'active' ? 'Active read' : 'Passive observation';
}

export function nextMonthlyReset(anchor: string | null | undefined, now: Date): string | null {
  const match = anchor?.match(/^(\d{4})-(\d{2})-(\d{2})$/);
  if (!match) return null;
  const day = Number(match[3]);
  const anchorDate = new Date(Date.UTC(Number(match[1]), Number(match[2]) - 1, day));
  if (anchorDate.getUTCDate() !== day || anchorDate.getUTCMonth() !== Number(match[2]) - 1) {
    return null;
  }
  for (let offset = -1; offset <= 2; offset += 1) {
    const probe = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() + offset, 1));
    const lastDay = new Date(Date.UTC(probe.getUTCFullYear(), probe.getUTCMonth() + 1, 0)).getUTCDate();
    const candidate = new Date(Date.UTC(probe.getUTCFullYear(), probe.getUTCMonth(), Math.min(day, lastDay)));
    if (candidate.getTime() > now.getTime()) {
      return candidate.toISOString().slice(0, 10);
    }
  }
  return null;
}

export function mutationError(error: unknown): string {
  if (isEtagMismatch(error)) {
    return 'This resource changed. Your edits have been kept. Cancel and reopen the latest version before saving again.';
  }
  const fields = fieldIssues(error);
  return fields.length ? fields.map((issue) => `${issue.field}: ${issue.message}`).join(' ') : errorMessage(error);
}

export type StatusBadgeSummary = { readonly label: string; readonly tone: StatusTone };

export function hasActiveUnavailability(value: string | null | undefined, now = Date.now()): boolean {
  if (!value) return false;
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) && parsed > now;
}

export function accountStatusBadge(account: CodeAccount, now = Date.now()): StatusBadgeSummary {
  if (!account.enabled) return { label: 'Disabled', tone: 'neutral' };
  if (account.health === 'deactivated') {
    return { label: 'Deactivated', tone: 'danger' };
  }
  if (account.grant_state === 'lapsed') {
    return { label: isRunnerAccount(account) ? 'Runner signed out' : 'Grant lapsed', tone: 'danger' };
  }
  if (account.draining) return { label: 'Draining', tone: 'warning' };
  if (
    hasActiveUnavailability(account.unavailable_until, now) ||
    account.cooldowns?.some((cooldown) => hasActiveUnavailability(cooldown.retry_at, now))
  )
    return { label: 'Cooldown', tone: 'warning' };
  if (account.eligible) return { label: 'Eligible', tone: 'success' };
  return { label: 'Ineligible', tone: 'warning' };
}

export function routeStatusBadge(route: CodeRoute): StatusBadgeSummary {
  if (!route.published_at) {
    return { label: route.enabled ? 'Draft' : 'Draft (disabled)', tone: 'neutral' };
  }
  if (route.has_unpublished_changes) {
    return {
      label: route.enabled ? `Unpublished changes · Rev ${route.revision}` : `Pending disable · Rev ${route.revision}`,
      tone: 'warning'
    };
  }
  if (!route.enabled) {
    return { label: `Disabled · Rev ${route.revision}`, tone: 'neutral' };
  }
  return { label: `Published · Rev ${route.revision}`, tone: 'success' };
}

export function allowanceShortSummary(account: CodeAccount, now = Date.now()): string {
  if (hasActiveUnavailability(account.unavailable_until, now)) {
    return `Retry ${formatDate(account.unavailable_until!)}`;
  }
  const allowance = account.allowance;
  if (allowance) {
    if (allowance.windows?.length) {
      const first = allowance.windows[0];
      if (first.unit === 'percent' && first.remaining_percent != null) {
        return `${first.remaining_percent}% remaining`;
      }
    }
    if (allowance.remaining_tokens != null) {
      return `${formatInteger(allowance.remaining_tokens)} tokens left`;
    }
    if (allowance.remaining_requests != null) {
      return `${formatInteger(allowance.remaining_requests)} requests left`;
    }
  }
  if (account.health === 'healthy') return 'Healthy';
  if (account.health !== 'unknown') return servingHealthLabel(account.health);
  return 'Not observed yet';
}

export function detectClientPlatform(): CodeClientConfiguration['platform'] {
  const agent = globalThis.navigator?.userAgent ?? '';
  if (/Mac/i.test(agent)) return 'macos';
  if (/Win/i.test(agent)) return 'windows';
  return 'linux';
}

export function suggestRouteSlug(seed: string): string {
  const cleaned = seed
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/^[^a-z0-9]+/, '')
    .replace(/-+/g, '-')
    .replace(/-$/, '')
    .slice(0, 64);
  return cleaned || 'team-coding';
}
