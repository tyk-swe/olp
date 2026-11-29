import { stateTitle } from '#lib/format.js';
import type { components } from '#lib/management/schema.js';
import type { NotificationDestination, NotificationRule } from './api';
import { notificationEvents } from './ruleDraft';

export type DestinationType = NonNullable<NotificationDestination['type']>;
export const destinationLabels: Record<DestinationType, string> = {
  webhook: 'Webhook',
  slack: 'Slack',
  msteams: 'Microsoft Teams',
  discord: 'Discord',
  pagerduty: 'PagerDuty',
  email: 'Email (SMTP)'
};
export const destinationTypes = (
  Object.keys(destinationLabels) as DestinationType[]
).map((value) => ({ value, label: destinationLabels[value] }));
export const ruleSubjectLabels: Record<
  components['schemas']['BudgetSubjectKind'],
  string
> = { api_key: 'API key', budget_group: 'Budget group' };
// Budget windows follow the installation's budget time zone, which may
// change, so the labels name no zone.
export const ruleWindowLabels: Record<
  components['schemas']['BudgetWindowKind'],
  string
> = { day: 'Budget day', week: 'Budget week', month: 'Budget month' };
export const isChat = (type: DestinationType) =>
  type === 'slack' || type === 'msteams' || type === 'discord';
export const secretRequired = (type: DestinationType) =>
  isChat(type) || type === 'pagerduty';

export function canChangeNotification(
  projectId: string | null | undefined,
  permissions: { project: boolean; installation: boolean }
): boolean {
  return projectId == null ? permissions.installation : permissions.project;
}

const configurationValues: Readonly<Record<string, string>> = {
  ttft: 'time to first token',
  latency: 'total latency'
};

export function subjectLabel(rule: NotificationRule): string {
  if (rule.event === 'provider.grant.lapsed') return 'Every provider';
  if (rule.subject_id == null) return '—';
  return `${rule.subject_kind === 'api_key' ? 'API key' : 'Budget group'} · ${rule.subject_name ?? rule.subject_id}`;
}

export function budgetThresholdLabel(
  rule: NotificationRule
): string | undefined {
  if (rule.event === 'budget.threshold' && rule.threshold_percent != null) {
    return `Threshold: ${rule.threshold_percent}%`;
  }
}

export function configurationLabel(rule: NotificationRule): string {
  const threshold = budgetThresholdLabel(rule);
  if (threshold) return threshold;
  const parts = Object.entries(rule.configuration ?? {}).map(([key, value]) => {
    const field = notificationEvents[rule.event].fields.find(
      (candidate) => candidate.key === key
    );
    const shown = configurationValues[String(value)] ?? String(value);
    return `${field?.label ?? stateTitle(key)}: ${shown}`;
  });
  return parts.length ? parts.join(', ') : '—';
}

export function windowLabel(
  windowKind: NotificationRule['window_kind']
): string {
  return windowKind ? ruleWindowLabels[windowKind] : '—';
}
