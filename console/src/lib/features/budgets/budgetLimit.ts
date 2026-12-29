import { formatBudget } from '#lib/format.js';

/** Current allowance is separate from the permanent editable policy. */
export function currentBudgetLimit(
  window: { limit: string | null; effective_limit?: string | null } | null | undefined
): string | null {
  if (!window) return null;
  return window.effective_limit !== undefined ? window.effective_limit : window.limit;
}

/** Credit is included in effective_limit and debt in accrued. Never apply either twice. */
export function rolloverText(amount?: string, currency?: string | null): string {
  if (!amount || !/[1-9]/.test(amount)) return '';
  const debt = amount.startsWith('-');
  return `Rollover ${debt ? 'debt' : 'credit'} ${formatBudget(debt ? amount.slice(1) : amount, currency)}`;
}
