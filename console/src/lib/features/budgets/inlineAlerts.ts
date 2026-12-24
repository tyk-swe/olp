import type { components } from '#lib/management/schema.js';
import type { CreateRuleInput, Destination, Rule, UpdateRuleInput } from '#lib/features/notifications/api.js';

export type BudgetSubjectKind = components['schemas']['BudgetSubjectKind'];
export type BudgetWindowKind = components['schemas']['BudgetWindowKind'];

export const alertPeriodLabels: Record<BudgetWindowKind, string> = { day: 'Daily', week: 'Weekly', month: 'Monthly' };

export interface InlineAlertRow {
  key: string;
  ruleId?: string;
  window_kind: BudgetWindowKind;
  threshold_percent: string;
  destination_id: string;
  name?: string;
}

export interface InlineAlertRowError {
  threshold_percent?: string;
  destination_id?: string;
  duplicate?: string;
}

export type InlineAlertValidation =
  { ok: true } | { ok: false; rowErrors: Record<string, InlineAlertRowError>; summary: string };

export function matchingThresholdRules(
  rules: readonly Rule[],
  subjectKind: BudgetSubjectKind,
  subjectId: string
): Rule[] {
  if (!subjectId) return [];
  return rules.filter(
    (rule) => rule.event === 'budget.threshold' && rule.subject_kind === subjectKind && rule.subject_id === subjectId
  );
}

export function inlineAlertRows(rules: readonly Rule[]): InlineAlertRow[] {
  return rules.map((rule) => ({
    key: rule.id,
    ruleId: rule.id,
    window_kind: rule.window_kind ?? 'month',
    threshold_percent: String(rule.threshold_percent ?? 80),
    destination_id: rule.destination_id,
    name: rule.name
  }));
}

export function availableDestinations(destinations: readonly Destination[], projectId?: string | null): Destination[] {
  const scope = projectId || null;
  return destinations.filter((destination) => (destination.project_id ?? null) === scope);
}

export function validateInlineAlerts(rows: readonly InlineAlertRow[]): InlineAlertValidation {
  const rowErrors: Record<string, InlineAlertRowError> = {};
  const seen = new Set<string>();
  let firstError = '';

  const setError = (key: string, field: keyof InlineAlertRowError, message: string) => {
    rowErrors[key] = { ...rowErrors[key], [field]: message };
    if (!firstError) firstError = message;
  };

  for (const row of rows) {
    const trimmed = row.threshold_percent.trim();
    const parsed = Number(trimmed);
    const validThreshold = trimmed !== '' && Number.isInteger(parsed) && parsed >= 1 && parsed <= 100;
    if (!validThreshold) {
      setError(row.key, 'threshold_percent', 'Threshold must be a whole percentage from 1 to 100.');
    }
    if (!row.destination_id) {
      setError(row.key, 'destination_id', 'Choose a destination.');
    }
    if (validThreshold && row.destination_id) {
      const fingerprint = `${row.window_kind}:${parsed}:${row.destination_id}`;
      if (seen.has(fingerprint)) {
        setError(row.key, 'duplicate', 'Duplicate alert for the same period, threshold, and destination.');
      } else {
        seen.add(fingerprint);
      }
    }
  }

  return firstError ? { ok: false, rowErrors, summary: firstError } : { ok: true };
}

export function inlineAlertsChanged(initialRules: readonly Rule[], rows: readonly InlineAlertRow[]): boolean {
  if (initialRules.length !== rows.length) return true;
  const byId = new Map(initialRules.map((rule) => [rule.id, rule]));
  for (const row of rows) {
    if (!row.ruleId) return true;
    const existing = byId.get(row.ruleId);
    if (!existing) return true;
    if (
      existing.window_kind !== row.window_kind ||
      existing.threshold_percent !== Number(row.threshold_percent.trim()) ||
      existing.destination_id !== row.destination_id
    ) {
      return true;
    }
  }
  return false;
}

export function defaultAlertName(subjectLabel: string, windowKind: BudgetWindowKind, thresholdPercent: number): string {
  const period = alertPeriodLabels[windowKind].toLowerCase();
  const base = `${subjectLabel.trim() || 'Budget'} ${period} ${thresholdPercent}% alert`;
  return base.slice(0, 120);
}

export interface SyncInlineAlertsParams {
  initialRules: readonly Rule[];
  rows: readonly InlineAlertRow[];
  subjectKind: BudgetSubjectKind;
  subjectId: string;
  projectId?: string | null;
  subjectLabel: string;
  create: (input: CreateRuleInput, requestId: string) => Promise<Rule>;
  update: (rule: Rule, input: UpdateRuleInput) => Promise<Rule>;
  remove: (rule: { id: string; etag: string }, requestId: string) => Promise<void>;
  newRequestId?: () => string;
}

export async function syncInlineAlerts(params: SyncInlineAlertsParams): Promise<void> {
  const {
    initialRules,
    rows,
    subjectKind,
    subjectId,
    projectId,
    subjectLabel,
    create,
    update,
    remove,
    newRequestId = () => crypto.randomUUID()
  } = params;

  const keptIds = new Set(rows.flatMap((row) => (row.ruleId ? [row.ruleId] : [])));
  const initialById = new Map(initialRules.map((rule) => [rule.id, rule]));

  // Delete removed rules first so replacing a threshold/window/destination doesn't collide on uniqueness.
  for (const rule of initialRules) {
    if (!keptIds.has(rule.id)) {
      await remove(rule, newRequestId());
    }
  }

  for (const row of rows) {
    const threshold = Number(row.threshold_percent.trim());
    if (row.ruleId) {
      const existing = initialById.get(row.ruleId);
      if (
        existing &&
        (existing.window_kind !== row.window_kind ||
          existing.threshold_percent !== threshold ||
          existing.destination_id !== row.destination_id)
      ) {
        await update(existing, {
          window_kind: row.window_kind,
          threshold_percent: threshold,
          destination_id: row.destination_id
        });
      }
    } else {
      await create(
        {
          name: defaultAlertName(subjectLabel, row.window_kind, threshold),
          event: 'budget.threshold',
          project_id: projectId || null,
          subject_kind: subjectKind,
          subject_id: subjectId,
          window_kind: row.window_kind,
          threshold_percent: threshold,
          destination_id: row.destination_id
        },
        newRequestId()
      );
    }
  }
}
