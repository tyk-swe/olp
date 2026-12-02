import type { CredentialSlot } from '#lib/domain/providers/api.js';
export type PaidTargetOption = {
  id: string;
  name: string;
  slots: CredentialSlot[];
};
import type {
  CodeAccount,
  CodeAllowanceWindow,
  CodeAttempt,
  CodeBudget,
  CodeClientConfiguration,
  CodeDecision,
  CodePool,
  CodeRoute
} from '#lib/features/code-mode/api.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import {
  errorMessage,
  fieldIssues,
  isEtagMismatch
} from '#lib/management/http.js';
import type { StatusTone } from '#lib/components/StatusBadge.svelte';
import { formatDate, formatInteger, formatUTCDate } from '#lib/format.js';

export const poolKindLabels: Record<CodePool['kind'], string> = {
  personal: 'Personal',
  shared: 'Shared'
};

export type CodeEditing =
  | { kind: 'accounts'; current?: CodeAccount }
  | { kind: 'pools'; current?: CodePool }
  | { kind: 'routes'; current?: CodeRoute }
  | { kind: 'budgets'; current?: CodeBudget };

const adapterLabels: Record<string, string> = {
  codex: 'Codex',
  claude: 'Claude',
  antigravity: 'Antigravity',
  opencode_go: 'OpenCode Go',
  zai_coding: 'GLM Coding Plan',
  minimax_plan: 'MiniMax M Plan',
  kimi_code: 'Kimi Code',
  qwen_token_plan: 'Qwen Token Plan'
} satisfies Partial<Record<CodeRoute['adapters'][number], string>>;

export function adapterLabel(adapter: string | null | undefined): string {
  return adapter ? (adapterLabels[adapter] ?? adapter) : 'No adapter';
}

export function showsExtraUsage(adapter: string | null | undefined): boolean {
  return adapter === 'kimi_code';
}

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

export function extraUsageValue(
  adapter: string | null | undefined,
  selected: string,
  recorded: boolean | null | undefined
): boolean | null {
  if (!showsExtraUsage(adapter)) return recorded ?? null;
  if (selected === '') return null;
  return selected === 'true';
}

export function providerProfilePending(
  creating: boolean,
  providerId: string,
  providerLoaded: boolean
): boolean {
  return creating && providerId !== '' && !providerLoaded;
}

const servingHealthLabels: Record<CodeAccount['health'], string> = {
  unknown: 'Unknown',
  healthy: 'Healthy',
  unavailable: 'Temporary upstream failure',
  quota_limited: 'Provider rate or quota limit'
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

export function cooldownClassLabel(
  cooldownClass: CodeCooldown['class']
): string {
  return cooldownClassLabels[cooldownClass];
}

export function cooldownSummary(cooldown: CodeCooldown): string {
  return `${cooldownClassLabel(cooldown.class)} · ${cooldown.model ?? 'All models'}`;
}

const clientLabels: Record<string, string> = {
  codex: 'Codex CLI',
  'claude-code': 'Claude Code',
  opencode: 'OpenCode'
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
  const used =
    window.used_value == null
      ? 'Unknown'
      : `${window.used_value} ${window.unit}`;
  const remaining =
    window.remaining_value == null
      ? 'Unknown'
      : `${window.remaining_value} ${window.unit}`;
  return `${used} used · ${remaining} remaining`;
}

export function allowanceChargeSummary(attempt: CodeAttempt): string {
  const charge = attempt.allowance_charge;
  if (charge == null) return 'Unknown, no charge observed';
  if (typeof charge.allowance !== 'number')
    return 'Charge reported without an allowance amount';
  const billed =
    typeof charge.billing_source === 'string'
      ? `, billed from ${charge.billing_source}`
      : '';
  return `Observed charge $${charge.allowance} of monthly limit${billed}`;
}

export function allowanceEvidenceLabel(
  evidence: CodeAllowanceWindow['evidence']
): string {
  return evidence === 'active' ? 'Active read' : 'Passive observation';
}

export function nextMonthlyReset(
  anchor: string | null | undefined,
  now: Date
): string | null {
  const match = anchor?.match(/^(\d{4})-(\d{2})-(\d{2})$/);
  if (!match) return null;
  const day = Number(match[3]);
  const anchorDate = new Date(
    Date.UTC(Number(match[1]), Number(match[2]) - 1, day)
  );
  if (
    anchorDate.getUTCDate() !== day ||
    anchorDate.getUTCMonth() !== Number(match[2]) - 1
  ) {
    return null;
  }
  for (let offset = -1; offset <= 2; offset += 1) {
    const probe = new Date(
      Date.UTC(now.getUTCFullYear(), now.getUTCMonth() + offset, 1)
    );
    const lastDay = new Date(
      Date.UTC(probe.getUTCFullYear(), probe.getUTCMonth() + 1, 0)
    ).getUTCDate();
    const candidate = new Date(
      Date.UTC(
        probe.getUTCFullYear(),
        probe.getUTCMonth(),
        Math.min(day, lastDay)
      )
    );
    if (candidate.getTime() > now.getTime()) {
      return candidate.toISOString().slice(0, 10);
    }
  }
  return null;
}

export function nativeModels(value: string): Validation<string[], never> {
  const models = value.split(/[\s,]+/).filter(Boolean);
  if (
    !models.length ||
    models.length > 100 ||
    models.some(
      (model) => !/^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$/.test(model)
    ) ||
    new Set(models).size !== models.length
  ) {
    return formProblem(
      'Enter 1–100 unique native model identifiers, separated by spaces or commas.'
    );
  }
  return { ok: true, value: models };
}

export function tokenLimit(value: string): Validation<number | null, never> {
  if (!value.trim()) return { ok: true, value: null };
  if (
    !/^\d+$/.test(value) ||
    !Number.isSafeInteger(Number(value)) ||
    Number(value) < 1
  ) {
    return formProblem(
      'Token limits must be positive whole numbers no greater than 9007199254740991.'
    );
  }
  return { ok: true, value: Number(value) };
}

export function mutationError(error: unknown): string {
  if (isEtagMismatch(error)) {
    return 'This resource changed. Your edits have been kept. Cancel and reopen the latest version before saving again.';
  }
  const fields = fieldIssues(error);
  return fields.length
    ? fields.map((issue) => `${issue.field}: ${issue.message}`).join(' ')
    : errorMessage(error);
}

export function utcWindowStart(value: string): string {
  return formatUTCDate(value);
}

export function reservationLabel(attempt: CodeAttempt): string {
  if (attempt.state === 'prepared') return 'Pending reservation';
  if (attempt.state === 'uncertain') return 'Retained uncertain reservation';
  if (attempt.state === 'bound_violation')
    return 'Bound violated, budgeted admission blocked';
  return 'Original reservation';
}

export function usageCertaintyLabel(attempt: CodeAttempt): string {
  if (attempt.state === 'prepared') return 'Awaiting dispatch';
  if (attempt.state === 'aborted') return 'Not dispatched';
  if (attempt.nonexecution && attempt.reported_tokens === 0)
    return 'Confirmed zero consumption';
  if (attempt.reported_tokens !== null) return 'Reported total';
  return 'Unknown consumption';
}

const decisionReasonLabels: Record<CodeDecision['reason'], string> = {
  chosen: 'Weighted selection',
  pin: 'Conversation pin',
  connection: 'Tree connection account'
};

export function decisionReasonLabel(reason: CodeDecision['reason']): string {
  return decisionReasonLabels[reason];
}

type CodeSkipClass = CodeDecision['skipped'][number]['class'];

const skipClassLabels: Record<CodeSkipClass, string> = {
  cooldown: 'in cooldown',
  busy: 'at the account generation limit',
  weight: 'weighted score',
  tree: 'tree account served',
  unavailable: 'allowance exhausted'
};

export function skipClassLabel(skipClass: CodeSkipClass): string {
  return skipClassLabels[skipClass];
}

export function recoveryReasonLabel(attempt: CodeAttempt): string {
  if (attempt.recovery_reason === 'credential_rejected')
    return 'Credential rejection, proven not executed';
  if (attempt.recovery_reason === 'quota_rejected')
    return 'Quota rejection, proven not executed';
  return 'Recovery reason not recorded';
}

export function refusalAdvice(code: string): string {
  if (code === 'code_account_busy')
    return 'Retry the same conversation shortly. The account has reached its simultaneous generation limit.';
  if (code === 'code_ip_not_allowed')
    return 'Check the API key’s allowed client networks and the gateway’s trusted-proxy configuration.';
  if (
    [
      'code_missing_attribution',
      'code_invalid_attribution',
      'code_pinned_attribution_override',
      'code_attribution_changed'
    ].includes(code)
  )
    return 'Check required and pinned attribution labels on the key and project, then retry after authority refresh.';
  if (code === 'code_workload_changed' || code === 'code_authority_revoked') {
    return 'Refresh the workload credential and retry after checking the issuer and route permissions.';
  }
  if (code.startsWith('code_end_user_'))
    return 'Check the API key’s configured end-user source. If that policy changed during admission, retry with the current identifier source.';
  if (code.includes('retired'))
    return 'This tree is permanently retired. Start a fresh independent conversation; this identifier cannot be reassigned.';
  if (code.includes('parent') || code.includes('identity'))
    return 'Verify the client conversation and parent identifiers. An unresolved child cannot start an independent binding.';
  if (code.includes('bound'))
    return 'This operation has no proven safe token bound, or exceeded its bound. Only budget-qualified operations can use a hard token budget.';
  if (code.includes('budget'))
    return 'Review UTC token windows, overlapping budgets and retained uncertainty. Missing usage is not zero.';
  if (
    code.includes('account') ||
    code.includes('principal') ||
    code.includes('grant')
  )
    return 'Check the pinned account, grant and serving health. Resume cannot switch accounts; a fresh independent conversation may select another eligible account.';
  if (
    code.includes('operation') ||
    code.includes('unsupported') ||
    code.includes('model')
  )
    return 'Check the qualified client, operation and native model permissions.';
  return 'Check current project, route, pool and key permissions. A stored pin never overrides revoked access.';
}

export type StatusBadgeSummary = {
  readonly label: string;
  readonly tone: StatusTone;
};

export function hasActiveUnavailability(
  value: string | null | undefined,
  now = Date.now()
): boolean {
  if (!value) return false;
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) && parsed > now;
}

export function accountStatusBadge(
  account: CodeAccount,
  now = Date.now()
): StatusBadgeSummary {
  if (!account.enabled) return { label: 'Disabled', tone: 'neutral' };
  if (account.grant_state === 'lapsed')
    return { label: 'Grant lapsed', tone: 'danger' };
  if (account.draining) return { label: 'Draining', tone: 'warning' };
  if (
    hasActiveUnavailability(account.unavailable_until, now) ||
    account.cooldowns?.some((cooldown) =>
      hasActiveUnavailability(cooldown.retry_at, now)
    )
  )
    return { label: 'Cooldown', tone: 'warning' };
  if (account.eligible) return { label: 'Eligible', tone: 'success' };
  return { label: 'Ineligible', tone: 'warning' };
}

export function routeStatusBadge(route: CodeRoute): StatusBadgeSummary {
  if (!route.published_at) {
    return {
      label: route.enabled ? 'Draft' : 'Draft (disabled)',
      tone: 'neutral'
    };
  }
  if (route.has_unpublished_changes) {
    return {
      label: route.enabled
        ? `Unpublished changes · Rev ${route.revision}`
        : `Pending disable · Rev ${route.revision}`,
      tone: 'warning'
    };
  }
  if (!route.enabled) {
    return { label: `Disabled · Rev ${route.revision}`, tone: 'neutral' };
  }
  return { label: `Published · Rev ${route.revision}`, tone: 'success' };
}

export function allowanceShortSummary(
  account: CodeAccount,
  now = Date.now()
): string {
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
    if (allowance.remaining_percent != null) {
      return `${allowance.remaining_percent}% remaining`;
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
