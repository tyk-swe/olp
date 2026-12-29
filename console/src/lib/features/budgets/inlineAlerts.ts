import type { QueryClient, QueryKey } from '@tanstack/svelte-query';
import type { components } from '#lib/management/schema.js';
import { errorMessage } from '#lib/management/http.js';
import {
  createRule,
  deleteRule,
  notificationQueries,
  updateRule,
  type CreateRuleInput,
  type Destination,
  type Rule,
  type UpdateRuleInput
} from '#lib/features/notifications/api.js';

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
  save?: string;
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
    destination_id: rule.destination_id ?? '',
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
      (existing.destination_id ?? '') !== row.destination_id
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
  create?: (input: CreateRuleInput, requestId: string) => Promise<Rule>;
  update?: (rule: Rule, input: UpdateRuleInput) => Promise<Rule>;
  remove?: (rule: { id: string; etag: string }, requestId: string) => Promise<void>;
  newRequestId?: () => string;
}

export interface InlineAlertsPlan {
  readonly initialRules: readonly Rule[];
  readonly rows: readonly InlineAlertRow[];
  reconcile: (result: SyncInlineAlertsResult) => void;
}

export class InlineAlertSyncError extends Error {
  constructor(message: string, options?: ErrorOptions) {
    super(message, options);
    this.name = 'InlineAlertSyncError';
  }
}

export async function saveInlineAlerts(
  plan: InlineAlertsPlan,
  subject: Omit<SyncInlineAlertsParams, 'initialRules' | 'rows'>
) {
  const result = await syncInlineAlerts({ ...subject, initialRules: plan.initialRules, rows: plan.rows });
  if (!result.ok) {
    plan.reconcile(result);
    throw new InlineAlertSyncError(
      formatAlertSyncFailure(result, { budgetSaved: false, subjectLabel: subject.subjectLabel })
    );
  }
}

export interface SaveInlineAlertsAndInvalidateOptions {
  queryClient: Pick<QueryClient, 'invalidateQueries'>;
  invalidateKeys: readonly QueryKey[];
  onError?: (cause: unknown) => void;
}

export async function saveInlineAlertsAndInvalidate(
  plan: InlineAlertsPlan,
  subject: Omit<SyncInlineAlertsParams, 'initialRules' | 'rows'>,
  options: SaveInlineAlertsAndInvalidateOptions
) {
  try {
    await saveInlineAlerts(plan, subject);
  } catch (cause) {
    options.onError?.(cause);
    await Promise.allSettled([
      ...options.invalidateKeys.map((queryKey) => options.queryClient.invalidateQueries({ queryKey })),
      options.queryClient.invalidateQueries({ queryKey: notificationQueries.root })
    ]);
    throw cause instanceof InlineAlertSyncError ? cause : new InlineAlertSyncError(errorMessage(cause), { cause });
  }
}

export interface InlineAlertFailure {
  action: 'delete' | 'update' | 'create';
  key?: string;
  ruleId?: string;
  message: string;
  cause: unknown;
}

export interface SyncInlineAlertsResult {
  ok: boolean;
  deletedIds: string[];
  updated: Array<{ key: string; rule: Rule }>;
  created: Array<{ key: string; rule: Rule }>;
  failures: InlineAlertFailure[];
  rowErrors: Record<string, InlineAlertRowError>;
  reconciledRows: InlineAlertRow[];
}

export async function syncInlineAlerts(params: SyncInlineAlertsParams): Promise<SyncInlineAlertsResult> {
  const {
    initialRules,
    rows,
    subjectKind,
    subjectId,
    projectId,
    subjectLabel,
    create = createRule,
    update = updateRule,
    remove = deleteRule,
    newRequestId = () => crypto.randomUUID()
  } = params;

  const keptIds = new Set(rows.flatMap((row) => (row.ruleId ? [row.ruleId] : [])));
  const initialById = new Map(initialRules.map((rule) => [rule.id, rule]));
  const deletedIds: string[] = [];
  const updated: Array<{ key: string; rule: Rule }> = [];
  const created: Array<{ key: string; rule: Rule }> = [];
  const failures: InlineAlertFailure[] = [];
  const rowErrors: Record<string, InlineAlertRowError> = {};

  // Delete removed rules first so replacing a threshold/window/destination doesn't collide on uniqueness.
  for (const rule of initialRules) {
    if (!keptIds.has(rule.id)) {
      try {
        await remove(rule, newRequestId());
        deletedIds.push(rule.id);
      } catch (cause) {
        failures.push({
          action: 'delete',
          ruleId: rule.id,
          message: errorMessage(cause, 'The alert rule could not be deleted.'),
          cause
        });
      }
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
          (existing.destination_id ?? '') !== row.destination_id)
      ) {
        try {
          const rule = await update(existing, {
            window_kind: row.window_kind,
            threshold_percent: threshold,
            destination_id: row.destination_id
          });
          updated.push({ key: row.key, rule });
        } catch (cause) {
          const message = errorMessage(cause, 'The alert rule could not be updated.');
          failures.push({ action: 'update', key: row.key, ruleId: row.ruleId, message, cause });
          rowErrors[row.key] = { ...rowErrors[row.key], save: message };
        }
      }
    } else {
      try {
        const rule = await create(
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
        created.push({ key: row.key, rule });
      } catch (cause) {
        const message = errorMessage(cause, 'The alert rule could not be created.');
        failures.push({ action: 'create', key: row.key, message, cause });
        rowErrors[row.key] = { ...rowErrors[row.key], save: message };
      }
    }
  }

  const createdByKey = new Map(created.map(({ key, rule }) => [key, rule]));
  const updatedByKey = new Map(updated.map(({ key, rule }) => [key, rule]));
  const reconciledRows = rows.map((row) => {
    const createdRule = createdByKey.get(row.key);
    if (createdRule) {
      return { ...row, key: createdRule.id, ruleId: createdRule.id, name: createdRule.name };
    }
    const updatedRule = updatedByKey.get(row.key);
    if (updatedRule) {
      return { ...row, name: updatedRule.name };
    }
    return row;
  });

  return { ok: failures.length === 0, deletedIds, updated, created, failures, rowErrors, reconciledRows };
}

export function formatAlertSyncFailure(
  result: SyncInlineAlertsResult,
  options: { budgetSaved: boolean; subjectLabel: string }
): string {
  const succeededCount = result.deletedIds.length + result.updated.length + result.created.length;
  const failedCount = result.failures.length;
  const firstFailure = result.failures[0]?.message ?? 'The control API could not complete the request.';

  const savedParts: string[] = [];
  if (options.budgetSaved) savedParts.push(`${options.subjectLabel} saved`);
  if (succeededCount > 0) {
    savedParts.push(`${succeededCount} alert ${succeededCount === 1 ? 'change' : 'changes'} saved`);
  }

  const failedPart =
    failedCount === 1
      ? `1 alert failed to save: ${firstFailure}`
      : `${failedCount} alerts failed to save. First error: ${firstFailure}`;

  if (savedParts.length === 0) {
    return failedCount === 1
      ? `Alert could not be saved: ${firstFailure}`
      : `${failedCount} alerts could not be saved. First error: ${firstFailure}`;
  }

  return `${savedParts.join(' and ')}, but ${failedPart}`;
}
