import { formatDate, stateTitle } from '#lib/format.js';
import type { EntityKind } from '#lib/navigation/entityLinks.js';
import type { components } from '#lib/management/schema.js';
import type { AlertFinding, Destination, Rule } from './api';
import { ruleEvents } from './ruleDraft';

export type DestinationType = NonNullable<Destination['type']>;
export const destinationLabels: Record<DestinationType, string> = {
  webhook: 'Webhook',
  slack: 'Slack',
  msteams: 'Microsoft Teams',
  discord: 'Discord',
  pagerduty: 'PagerDuty',
  email: 'Email (SMTP)'
};
export const destinationTypes = (Object.keys(destinationLabels) as DestinationType[]).map((value) => ({
  value,
  label: destinationLabels[value]
}));
export const ruleSubjectLabels: Record<components['schemas']['BudgetSubjectKind'], string> = {
  api_key: 'API key',
  budget_group: 'Budget group',
  project: 'Project budget',
  organization: 'Organization budget',
  installation: 'Installation budget'
};
// Budget windows follow the installation's budget time zone, which may
// change, so the labels name no zone.
export const ruleWindowLabels: Record<components['schemas']['BudgetWindowKind'], string> = {
  day: 'Budget day',
  week: 'Budget week',
  month: 'Budget month'
};
export const isChat = (type: DestinationType) => type === 'slack' || type === 'msteams' || type === 'discord';
export const secretRequired = (type: DestinationType) => isChat(type) || type === 'pagerduty';

export function canChangeNotification(
  projectId: string | null | undefined,
  permissions: { project: boolean; installation: boolean }
): boolean {
  return projectId == null ? permissions.installation : permissions.project;
}

const configurationValues: Readonly<Record<string, string>> = { ttft: 'time to first token', latency: 'total latency' };

export function subjectLabel(rule: Rule): string {
  if (rule.event === 'provider.grant.lapsed') return 'Every provider';
  if (rule.subject_id == null) return '—';
  const kind = rule.subject_kind ? (ruleSubjectLabels[rule.subject_kind] ?? rule.subject_kind) : 'Budget';
  return `${kind} · ${rule.subject_name ?? rule.subject_id}`;
}

export function budgetThresholdLabel(rule: Rule): string | undefined {
  if (rule.event === 'budget.threshold' && rule.threshold_percent != null) {
    return `Threshold: ${rule.threshold_percent}%`;
  }
}

export function configurationLabel(rule: Rule): string {
  const threshold = budgetThresholdLabel(rule);
  if (threshold) return threshold;
  const parts = Object.entries(rule.configuration ?? {}).map(([key, value]) => {
    const field = ruleEvents[rule.event].fields.find((candidate) => candidate.key === key);
    const shown = configurationValues[String(value)] ?? String(value);
    return `${field?.label ?? stateTitle(key)}: ${shown}`;
  });
  return parts.length ? parts.join(', ') : '—';
}

export function windowLabel(windowKind: Rule['window_kind']): string {
  return windowKind ? ruleWindowLabels[windowKind] : '—';
}

export type AlertResourceRef =
  | { type: 'entity'; kind: EntityKind; id: string; label: string }
  | { type: 'route'; path: 'usage' | 'budgets/limit'; label: string }
  | { type: 'text'; label: string };

function str(record: Record<string, unknown>, key: string): string | undefined {
  const value = record[key];
  return typeof value === 'string' && value.trim() ? value.trim() : undefined;
}

function num(record: Record<string, unknown>, key: string): number | undefined {
  const value = record[key];
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value))) return Number(value);
  return undefined;
}

export function alertAffectedResource(finding: AlertFinding): AlertResourceRef {
  const ev = finding.evidence ?? {};
  const providerId = str(ev, 'provider_id');
  if (providerId) {
    return { type: 'entity', kind: 'provider', id: providerId, label: str(ev, 'provider_name') ?? providerId };
  }
  const routeId = str(ev, 'route_id');
  if (routeId) {
    return { type: 'entity', kind: 'route', id: routeId, label: str(ev, 'route_name') ?? routeId };
  }
  const apiKeyId = str(ev, 'api_key_id');
  if (apiKeyId) {
    return { type: 'entity', kind: 'api_key', id: apiKeyId, label: str(ev, 'api_key_name') ?? apiKeyId };
  }
  const subjectKind = str(ev, 'subject_kind');
  const subjectId = str(ev, 'subject_id');
  const subjectName = str(ev, 'subject_name');
  if (subjectKind === 'api_key' && subjectId) {
    return { type: 'entity', kind: 'api_key', id: subjectId, label: subjectName ?? subjectId };
  }
  if (subjectKind === 'budget_group' && subjectId) {
    return { type: 'entity', kind: 'budget_group', id: subjectId, label: subjectName ?? subjectId };
  }
  if (subjectKind === 'project' && subjectId) {
    return { type: 'entity', kind: 'project', id: subjectId, label: subjectName ?? finding.project_name ?? subjectId };
  }
  if (subjectKind === 'installation') {
    return { type: 'route', path: 'budgets/limit', label: 'Installation budget' };
  }
  if (finding.event === 'spend.spike' || finding.event === 'report.spend') {
    return {
      type: 'route',
      path: 'usage',
      label: finding.project_name ? `${finding.project_name} usage` : 'Usage summary'
    };
  }
  if (finding.project_id) {
    return {
      type: 'entity',
      kind: 'project',
      id: finding.project_id,
      label: finding.project_name ?? finding.project_id
    };
  }
  return { type: 'text', label: finding.subject || '—' };
}

export function alertEvidenceSummary(finding: AlertFinding): string {
  const ev = finding.evidence ?? {};
  const parts: string[] = [];

  if (finding.event === 'spend.spike') {
    const spend = str(ev, 'spend');
    const baseline = str(ev, 'baseline');
    const currency = str(ev, 'currency') ?? '';
    const pct = str(ev, 'increase_percent');
    if (spend && baseline) {
      parts.push(`${spend}${currency ? ` ${currency}` : ''} vs ${baseline}${currency ? ` ${currency}` : ''} baseline`);
    }
    if (pct) parts.push(`+${pct}%`);
    const day = str(ev, 'day');
    if (day) parts.push(`UTC ${day}`);
  } else if (finding.event === 'budget.threshold' || finding.event === 'budget.exhausted') {
    const accrued = str(ev, 'accrued');
    const limit = str(ev, 'limit');
    const currency = str(ev, 'currency') ?? '';
    const pct = num(ev, 'threshold_percent');
    if (accrued && limit) {
      parts.push(`${accrued} / ${limit}${currency ? ` ${currency}` : ''}`);
    }
    if (pct != null) parts.push(`${pct}% threshold`);
    const win = str(ev, 'window_id');
    if (win) parts.push(win);
  } else if (finding.event === 'provider.error_rate') {
    const observed = str(ev, 'observed') ?? str(ev, 'error_rate');
    const threshold = str(ev, 'threshold');
    const samples = num(ev, 'samples');
    if (observed && threshold) parts.push(`${observed} (threshold ${threshold})`);
    else if (observed) parts.push(`Rate ${observed}`);
    if (samples != null) parts.push(`${samples} samples`);
  } else if (finding.event === 'route.latency') {
    const observed = str(ev, 'observed');
    const threshold = str(ev, 'threshold');
    const metric = str(ev, 'metric');
    if (observed && threshold) parts.push(`${observed} ms (threshold ${threshold} ms)`);
    else if (observed) parts.push(`${observed} ms`);
    if (metric) parts.push(metric === 'ttft' ? 'TTFT' : 'Total latency');
  } else if (finding.event === 'model.retirement') {
    const model = str(ev, 'model_name') ?? str(ev, 'model_id');
    const retiresAt = str(ev, 'retires_at') ?? str(ev, 'retirement_date');
    if (model) parts.push(model);
    if (retiresAt) parts.push(`Retires ${formatDate(retiresAt)}`);
  } else if (finding.event === 'key.expiring') {
    const reason = str(ev, 'reason');
    const dueAt = str(ev, 'due_at');
    if (reason) parts.push(stateTitle(reason));
    if (dueAt) parts.push(`Due ${formatDate(dueAt)}`);
  } else if (finding.event === 'key.rotated') {
    const rotatedAt = str(ev, 'rotated_at');
    const claimExpiresAt = str(ev, 'claim_expires_at');
    if (rotatedAt) parts.push(`Rotated ${formatDate(rotatedAt)}`);
    if (claimExpiresAt) parts.push(`Claim until ${formatDate(claimExpiresAt)}`);
  } else if (finding.event === 'provider.grant.lapsed') {
    const ver = num(ev, 'credential_version');
    if (ver != null) parts.push(`Credential v${ver}`);
  } else if (finding.event === 'report.spend') {
    const total = str(ev, 'total_spend') ?? str(ev, 'spend');
    const currency = str(ev, 'currency') ?? '';
    const period = str(ev, 'period');
    if (total) parts.push(`${total}${currency ? ` ${currency}` : ''}`);
    if (period) parts.push(stateTitle(period));
  } else {
    const observed = str(ev, 'observed');
    const threshold = str(ev, 'threshold');
    if (observed && threshold) parts.push(`${observed} (threshold ${threshold})`);
    else if (observed) parts.push(observed);
    const reason = str(ev, 'reason') ?? str(ev, 'recovery_reason');
    if (reason) parts.push(stateTitle(reason));
  }

  return parts.length ? parts.join(' · ') : '—';
}
