import { behaviorServerFields, behaviorForm, behaviorInput, type BehaviorField } from './budgetBehavior.js';
import { validated } from '#lib/editing/validation.js';
import type { BudgetPolicy } from './api';
import { limitErrors, limitForm, limitsInput, type LimitForm } from './limitForm';

export type AggregateBudgetField =
  | BehaviorField
  | 'daily_cost_limit'
  | 'weekly_cost_limit'
  | 'monthly_cost_limit'
  | 'total_cost_limit'
  | 'budget_duration'
  | 'enforcement_mode';

export type AggregateBudgetDraft = Pick<
  LimitForm,
  | BehaviorField
  | 'daily_cost_limit'
  | 'weekly_cost_limit'
  | 'monthly_cost_limit'
  | 'total_cost_limit'
  | 'budget_duration'
  | 'cost_basis'
  | 'enforcement_mode'
>;

export const aggregateBudgetServerFields: Readonly<Record<string, AggregateBudgetField>> = {
  ...behaviorServerFields,
  daily_cost_limit: 'daily_cost_limit',
  weekly_cost_limit: 'weekly_cost_limit',
  monthly_cost_limit: 'monthly_cost_limit',
  total_cost_limit: 'total_cost_limit',
  budget_duration: 'budget_duration',
  enforcement_mode: 'enforcement_mode'
};

export function aggregateBudgetDraft(policy?: BudgetPolicy | null): AggregateBudgetDraft {
  return {
    ...behaviorForm(policy),
    cost_basis: policy?.cost_basis ?? 'cost',
    enforcement_mode: policy?.enforcement_mode ?? 'hard',
    daily_cost_limit: policy?.daily_cost_limit ?? '',
    weekly_cost_limit: policy?.weekly_cost_limit ?? '',
    monthly_cost_limit: policy?.monthly_cost_limit ?? '',
    total_cost_limit: policy?.total_cost_limit ?? '',
    budget_duration: policy?.budget_duration ?? ''
  };
}

export function aggregateBudgetPolicy(draft: AggregateBudgetDraft): BudgetPolicy | null {
  const input = limitsInput({ ...limitForm(), ...draft });
  return input.daily_cost_limit || input.weekly_cost_limit || input.monthly_cost_limit || input.total_cost_limit
    ? {
        ...behaviorInput(draft, draft.enforcement_mode),
        daily_cost_limit: input.daily_cost_limit,
        monthly_cost_limit: input.monthly_cost_limit,
        weekly_cost_limit: input.weekly_cost_limit,
        total_cost_limit: input.total_cost_limit,
        budget_duration: input.budget_duration,
        cost_basis: input.cost_basis,
        enforcement_mode: input.enforcement_mode ?? 'hard'
      }
    : null;
}

export function validateAggregateBudget(draft: AggregateBudgetDraft) {
  const errors = limitErrors({ ...limitForm(), ...draft });
  const policy = aggregateBudgetPolicy(draft);
  if (draft.enforcement_mode === 'throttle' && !policy) {
    return validated({ ...errors, enforcement_mode: 'Set a budget before enabling throttling.' }, () => policy);
  }
  return validated(errors, () => policy);
}
