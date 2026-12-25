import { isPositiveAmount } from '#lib/editing/formats.js';
import { normalizeDecimal, wholeNumber, validated, type Validation } from '#lib/editing/validation.js';
import { isValidBudgetDuration } from '#lib/features/budgets/limitForm.js';
import { ADMISSION_PRIORITIES } from '#lib/management/enums.js';
import { keyNetworkError } from './keyNetwork';

export type ApiKeyFormValue = {
  name: string;
  allowedCIDRs?: string;
  requestsPerMinute?: number;
  tokensPerMinute?: number;
  maxConcurrency?: number;
  dailyCostLimit?: string;
  monthlyCostLimit?: string;
  weeklyCostLimit?: string;
  totalCostLimit?: string;
  budgetDuration?: string;
  /** `datetime-local` control value, or an empty string when no expiry is set. */
  expiresAt?: string;
  /** Admission classes; empty means normal, and a ceiling of the default. */
  priority?: string;
  maxPriority?: string;
};

const priorityRank: readonly string[] = ADMISSION_PRIORITIES;

export function validateApiKey(value: ApiKeyFormValue): Record<string, string> {
  const errors: Record<string, string> = {};
  const name = value.name.trim();
  if (!name) errors.name = 'Enter a name.';
  else if ([...name].length > 100) errors.name = 'Use 100 characters or fewer.';

  for (const field of ['requestsPerMinute', 'tokensPerMinute', 'maxConcurrency'] as const) {
    const limit = value[field];
    if (limit !== undefined && (!Number.isInteger(limit) || limit < 1)) {
      errors[field] = 'Use a positive whole number.';
    }
  }

  for (const field of ['requestsPerMinute', 'maxConcurrency'] as const) {
    const limit = value[field];
    if (limit !== undefined && Number.isInteger(limit) && limit > 2_147_483_647) {
      errors[field] = 'Use a positive whole number of at most 2147483647.';
    }
  }

  for (const field of ['dailyCostLimit', 'weeklyCostLimit', 'monthlyCostLimit', 'totalCostLimit'] as const) {
    const limit = value[field] ? normalizeDecimal(value[field]) : '';
    if (limit && !isPositiveAmount(limit)) {
      errors[field] = 'Use a positive decimal with at most 12 digits before and after the decimal point.';
    }
  }

  const budgetDuration = value.budgetDuration?.trim() ?? '';
  if (budgetDuration) {
    if (!isValidBudgetDuration(budgetDuration)) {
      errors.budgetDuration = 'Use a positive duration like 1h, 10d, or 30d (units m, h, d, w; between 1m and 3650d).';
    } else if (!normalizeDecimal(value.totalCostLimit ?? '')) {
      errors.budgetDuration = 'Budget duration requires a total / lifetime cost budget.';
    }
  }

  if (value.expiresAt) {
    const expiry = new Date(value.expiresAt);
    if (Number.isNaN(expiry.valueOf())) {
      errors.expiresAt = 'Enter a valid expiry date and time.';
    }
  }
  if (value.maxPriority && priorityRank.indexOf(value.priority || 'normal') < priorityRank.indexOf(value.maxPriority))
    errors.priority = 'The default priority cannot exceed the highest one.';
  const networkError = keyNetworkError(value.allowedCIDRs ?? '');
  if (networkError) errors.allowedCIDRs = networkError;
  return errors;
}

export function validateOverlap(seconds: string): Validation<number, 'overlap'> {
  const overlap = wholeNumber(seconds, { max: 86400 }, 'Use a whole number of seconds from 0 to 86400.');
  return validated({ overlap }, () => Number(seconds));
}
