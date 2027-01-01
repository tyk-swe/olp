import type { components } from '#lib/management/schema.js';
import { behaviorInput } from '#lib/features/budgets/budgetBehavior.js';
import { normalizeDecimal } from '#lib/editing/validation.js';
import { validAttributionKey, validAttributionValue } from '../attribution/policy';
import { limitFields, limitForm, limitsError, type LimitForm } from '#lib/features/budgets/limitForm.js';
type Budgets = components['schemas']['AttributionBudgets'];
export const rateFields = limitFields.filter((field) => field.kind === 'numeric');
export const costFields = limitFields.filter((field) => field.kind === 'decimal');
export type BudgetForm = { id: string; label: string; value: string; limits: LimitForm }[];
export function budgetForm(budgets?: Budgets | null): BudgetForm {
  return Object.entries(budgets ?? {}).flatMap(([label, values]) =>
    Object.entries(values).map(([value, limits]) => ({
      id: crypto.randomUUID(),
      label,
      value,
      limits: limitForm(limits)
    }))
  );
}
export function budgetInput(form: BudgetForm): Budgets {
  const groups = new Map<string, [string, components['schemas']['BudgetPolicy']][]>();
  for (const row of form) {
    const label = row.label.trim();
    const entries = groups.get(label) ?? [];
    entries.push([
      row.value.trim(),
      {
        ...Object.fromEntries(
          rateFields.flatMap(({ key }) => {
            const value = row.limits[key].trim();
            return value ? [[key, Number(value)]] : [];
          })
        ),
        ...Object.fromEntries(costFields.map(({ key }) => [key, normalizeDecimal(row.limits[key]) || null])),
        budget_duration: row.limits.budget_duration.trim() || null,
        cost_basis: row.limits.cost_basis === 'charge' ? 'charge' : 'cost',
        enforcement_mode:
          row.limits.enforcement_mode === 'throttle' || row.limits.enforcement_mode === 'soft'
            ? row.limits.enforcement_mode
            : 'hard',
        ...behaviorInput(row.limits, row.limits.enforcement_mode)
      }
    ]);
    groups.set(label, entries);
  }
  return Object.fromEntries([...groups].map(([label, entries]) => [label, Object.fromEntries(entries)]));
}
export function budgetError(form: BudgetForm): string {
  if (form.length > 64) return 'Use at most 64 label/value budgets.';
  const pairs = new Set<string>();
  for (const row of form) {
    const label = row.label.trim();
    const value = row.value.trim();
    const pair = JSON.stringify([label, value]);
    if (!validAttributionKey(label) || !validAttributionValue(value) || pairs.has(pair))
      return 'Enter a valid, unique label and value pair for each budget.';
    pairs.add(pair);
    const error = limitsError(row.limits);
    if (error) return error;
    const hasCost = costFields.some(({ key }) => row.limits[key].trim());
    const hasRate = rateFields.some(({ key }) => row.limits[key].trim());
    if (!hasCost && !hasRate) return 'Enter at least one cost cap or rate limit for each pair, or remove its budget.';
    if (!hasCost && (row.limits.enforcement_mode === 'soft' || row.limits.enforcement_mode === 'throttle'))
      return 'Soft and throttle enforcement modes require at least one cost cap.';
  }
  return '';
}
