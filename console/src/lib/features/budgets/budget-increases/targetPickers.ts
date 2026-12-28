import type { EntityOption } from '#lib/components/entityOptions.js';
import { isSha256Hex } from '#lib/editing/validation.js';
import { formatCost, formatInteger } from '#lib/format.js';
import { unwrap } from '#lib/management/http.js';
import { PICKER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';

type UsageBreakdownResponse = components['schemas']['UsageBreakdownResponse'];
type UsageBreakdownItem = components['schemas']['UsageBreakdownItem'];
type ProjectAttributionBudgets = components['schemas']['ProjectAttributionBudgets'];
type ProjectAttributionPolicy = components['schemas']['ProjectAttributionPolicy'];
type AggregateBudgetUsage = components['schemas']['AggregateBudgetUsage'];
type BudgetWindowKind = components['schemas']['BudgetWindowKind'];

export type EndUserScopeKind = 'key_end_user' | 'project_end_user';

const RECENT_USAGE_WINDOW_MS = 7 * 24 * 60 * 60 * 1000;
const MINUTE_MS = 60 * 1000;

export function truncateDigest(digest: string): string {
  const trimmed = digest.trim();
  if (trimmed.length <= 16) return trimmed;
  return `${trimmed.slice(0, 8)}…${trimmed.slice(-4)}`;
}

export function recentUsageRange(now = Date.now()): { start: string; end: string } {
  const alignedEnd = Math.floor(now / MINUTE_MS) * MINUTE_MS;
  return {
    start: new Date(alignedEnd - RECENT_USAGE_WINDOW_MS).toISOString(),
    end: new Date(alignedEnd).toISOString()
  };
}

export async function listEndUserDigests(
  kind: EndUserScopeKind,
  resourceId: string,
  signal?: AbortSignal
): Promise<UsageBreakdownItem[]> {
  const { start, end } = recentUsageRange();
  const response: UsageBreakdownResponse = unwrap(
    await apiClient.GET('/api/v1/usage/breakdown', {
      params: {
        query: {
          start,
          end,
          dimension: 'end_user',
          limit: PICKER_PAGE_SIZE,
          ...(kind === 'key_end_user' ? { api_key_id: resourceId } : { project_id: resourceId })
        }
      },
      signal
    })
  );
  return response.items;
}

export function toEndUserDigestOptions(items: readonly UsageBreakdownItem[] | undefined): EntityOption[] {
  if (!items?.length) return [];
  const seen = new Set<string>();
  const options: EntityOption[] = [];
  for (const item of items) {
    const digest = item.dimension.trim().toLowerCase();
    if (!isSha256Hex(digest) || seen.has(digest)) continue;
    seen.add(digest);
    const spend =
      item.estimated_cost !== null && item.estimated_cost !== undefined && item.estimated_cost !== ''
        ? `${formatCost(item.estimated_cost, item.currency)} (7d)`
        : `${formatInteger(item.request_count)} ${item.request_count === 1 ? 'request' : 'requests'} (7d)`;
    options.push({ value: digest, label: truncateDigest(digest), detail: spend });
  }
  return options;
}

export async function getProjectAttributionBudgets(
  projectId: string,
  signal?: AbortSignal
): Promise<ProjectAttributionBudgets> {
  return unwrap(
    await apiClient.GET('/api/v1/projects/{project_id}/attribution-budgets', {
      params: { path: { project_id: projectId } },
      signal
    })
  );
}

export async function getProjectAttributionPolicy(
  projectId: string,
  signal?: AbortSignal
): Promise<ProjectAttributionPolicy> {
  return unwrap(
    await apiClient.GET('/api/v1/projects/{project_id}/attribution-policy', {
      params: { path: { project_id: projectId } },
      signal
    })
  );
}

function formatAccruedSpend(usage: AggregateBudgetUsage | undefined, windowKind: BudgetWindowKind): string | undefined {
  if (!usage) return undefined;
  if (windowKind === 'week') {
    return `${formatCost(usage.weekly?.accrued ?? '0', 'USD')} this week`;
  }
  if (windowKind === 'month') {
    return `${formatCost(usage.monthly.accrued, 'USD')} this month`;
  }
  return `${formatCost(usage.daily.accrued, 'USD')} today`;
}

export function toAttributionLabelOptions(
  budgetsDoc: ProjectAttributionBudgets | undefined,
  policyDoc: ProjectAttributionPolicy | undefined
): EntityOption[] {
  const budgets = budgetsDoc?.budgets ?? {};
  const usage = budgetsDoc?.usage ?? {};
  const requiredKeys = new Set(policyDoc?.policy?.required_attribution_keys ?? []);
  const defaults = policyDoc?.policy?.attribution_defaults ?? {};

  const labels = new Set<string>([
    ...Object.keys(budgets),
    ...Object.keys(usage),
    ...requiredKeys,
    ...Object.keys(defaults)
  ]);

  return [...labels]
    .filter((label) => label.trim().length > 0)
    .sort((a, b) => a.localeCompare(b))
    .map((label) => {
      const valueCount = new Set([
        ...Object.keys(budgets[label] ?? {}),
        ...Object.keys(usage[label] ?? {}),
        ...(defaults[label] ? [defaults[label]] : [])
      ]).size;
      const details: string[] = [];
      if (valueCount > 0) details.push(`${valueCount} ${valueCount === 1 ? 'value' : 'values'}`);
      if (requiredKeys.has(label)) details.push('required');
      else if (defaults[label]) details.push(`default: ${defaults[label]}`);
      return { value: label, label, detail: details.length ? details.join(' · ') : undefined };
    });
}

export function toAttributionValueOptions(
  label: string,
  windowKind: BudgetWindowKind,
  budgetsDoc: ProjectAttributionBudgets | undefined,
  policyDoc: ProjectAttributionPolicy | undefined
): EntityOption[] {
  const key = label.trim();
  if (!key) return [];
  const budgetValues = budgetsDoc?.budgets?.[key] ?? {};
  const usageValues = budgetsDoc?.usage?.[key] ?? {};
  const defaultValue = policyDoc?.policy?.attribution_defaults?.[key];

  const values = new Set<string>([
    ...Object.keys(budgetValues),
    ...Object.keys(usageValues),
    ...(defaultValue ? [defaultValue] : [])
  ]);

  return [...values]
    .filter((value) => value.trim().length > 0)
    .sort((a, b) => a.localeCompare(b))
    .map((value) => {
      const spend = formatAccruedSpend(usageValues[value], windowKind);
      const details: string[] = [];
      if (spend) details.push(spend);
      if (defaultValue === value) details.push('default');
      return { value, label: value, detail: details.length ? details.join(' · ') : undefined };
    });
}
