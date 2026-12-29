import { isDecimal } from '#lib/editing/formats.js';
import { currentBudgetLimit } from '#lib/features/budgets/budgetLimit.js';
import type { components } from '#lib/management/schema.js';

type Schemas = components['schemas'];

export type ApiKeyBudget = Schemas['ApiKeyBudgetResponse'];
export type BudgetWindowName = 'daily' | 'weekly' | 'monthly' | 'total';

export type BudgetState = 'policy' | 'unlimited' | 'within' | 'exhausted' | 'reached' | 'unknown';

function split(value: string): [string, string] | null {
  if (value.trim() !== value || !isDecimal(value)) return null;
  const [integer, fraction = ''] = value.split('.');
  return [integer.replace(/^0+(?=\d)/, ''), fraction];
}

// Compare decimal digits directly because accrued spend and limits exceed double precision.
export function compareDecimalStrings(left: string, right: string): number | null {
  const first = split(left);
  const second = split(right);
  if (!first || !second) return null;
  if (first[0].length !== second[0].length) return first[0].length < second[0].length ? -1 : 1;
  if (first[0] !== second[0]) return first[0] < second[0] ? -1 : 1;
  const width = Math.max(first[1].length, second[1].length);
  const firstFraction = first[1].padEnd(width, '0');
  const secondFraction = second[1].padEnd(width, '0');
  if (firstFraction === secondFraction) return 0;
  return firstFraction < secondFraction ? -1 : 1;
}

export function budgetWindowState(budget: ApiKeyBudget, name: BudgetWindowName): BudgetState {
  if (budget.enforcement_active === false) return 'policy';
  const window = budget[name];
  if (!window) return 'unknown';
  const limit = currentBudgetLimit(window);
  if (limit === null) return 'unlimited';
  const order = compareDecimalStrings(window.accrued, limit);
  if (order === null) return 'unknown';
  if (order < 0) return 'within';
  // The server decides whether a reached limit actually blocks requests.
  if (budget.enforcement_state) return budget.enforcement_state === 'exhausted' ? 'exhausted' : 'reached';
  return budget.enforcement_mode && budget.enforcement_mode !== 'hard' ? 'reached' : 'exhausted';
}

const WORST_FIRST: BudgetState[] = ['policy', 'exhausted', 'reached', 'unknown', 'within'];

export function budgetState(budget: ApiKeyBudget): BudgetState {
  const windows = [
    budgetWindowState(budget, 'daily'),
    budgetWindowState(budget, 'monthly'),
    ...(budget.weekly ? [budgetWindowState(budget, 'weekly')] : []),
    ...(budget.total ? [budgetWindowState(budget, 'total')] : [])
  ];
  return WORST_FIRST.find((state) => windows.includes(state)) ?? 'unlimited';
}

export function budgetStateLabel(state: BudgetState): string {
  switch (state) {
    case 'policy':
      return 'Saved policy · not enforced';
    case 'exhausted':
      return 'Budget exhausted';
    case 'reached':
      return 'Budget limit reached';
    case 'unknown':
      return 'Budget state unknown';
    case 'within':
      return 'Within budget';
    case 'unlimited':
      return 'No cost budget';
  }
}

export function budgetStateNote(state: BudgetState): string | null {
  switch (state) {
    case 'policy':
      return 'Budget enforcement is inactive on this installation. Accrued amounts may omit traffic sent without accounting.';
    case 'exhausted':
      return 'Requests with this key are refused while this budget is exhausted.';
    case 'reached':
      return 'Window limit reached.';
    case 'unknown':
      return 'The server reported an amount this console cannot compare, so remaining budget is unknown.';
    default:
      return null;
  }
}
