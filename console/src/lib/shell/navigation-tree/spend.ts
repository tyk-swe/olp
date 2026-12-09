import type { NavigationSection } from './types.js';
import { item, tab } from './helpers.js';

export const SPEND_SECTION: NavigationSection = {
  label: 'Spend',
  items: [
    item('Usage', 'usage', 'usage', 'Tokens, requests and cost across your traffic', {
      tabs: [
        tab('Summary', 'usage', 'GET /api/v1/usage/summary'),
        tab('Routing savings', 'usage/routing', 'GET /api/v1/usage/selector-savings'),
        tab('Reconciliation', 'usage/reconciliation', 'GET /api/v1/usage/reconciliation'),
        tab('Cost calculator', 'usage/calculator', 'POST /api/v1/pricing/quote')
      ]
    }),
    item('Budgets', 'budgets', 'wallet', 'Spending limits and requests to raise them', {
      tabs: [
        tab('Installation limit', 'budgets/limit', 'GET /api/v1/budgets/installation'),
        tab('Budget groups', 'budgets/groups', 'GET /api/v1/budget-groups'),
        tab('Increase requests', 'budgets/increases', 'GET /api/v1/budget-increases'),
        tab('Pending agent spend', 'budgets/exposure', 'GET /api/v1/execution-debits')
      ]
    }),
    item('Pricing', 'pricing', 'tag', 'How request costs are calculated', {
      tabs: [
        tab('Price lists', 'pricing/sources', 'GET /api/v1/pricing/sources'),
        tab('Discounts', 'pricing/discounts', 'GET /api/v1/pricing/discounts'),
        tab('Rate cards', 'pricing/rate-cards', 'GET /api/v1/rate-cards'),
        tab('Price changes', 'pricing/revisions', 'GET /api/v1/pricing/revisions')
      ]
    })
  ]
};
