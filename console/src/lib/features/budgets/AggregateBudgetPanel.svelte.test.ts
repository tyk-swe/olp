import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import AggregateBudgetPanel from './AggregateBudgetPanel.svelte';

const budget = {
  policy: null,
  etag: 'original',
  usage: { daily: { accrued: '0' }, weekly: { accrued: '0' }, monthly: { accrued: '0' }, unpriced_attempts: 0 }
};

it('reports each refused budget limit at the input that holds it', async () => {
  const writes = vi.fn();
  serve(
    async (request) => {
      if (request.method === 'GET') return json(budget);
      writes(await request.json());
      return json(
        {
          title: 'Validation failed',
          status: 422,
          errors: { monthly_cost_limit: [{ code: 'invalid', message: 'This cap is too low.' }] }
        },
        422
      );
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(AggregateBudgetPanel, { projectId: 'project' }, { attach: true });
  const daily = await eventually(() => findControl(target, 'Daily cost limit (USD)'));
  const weekly = findControl(target, 'Weekly cost limit (USD)');
  const monthly = findControl(target, 'Monthly cost limit (USD)');

  setFieldValue(daily, '0');
  setFieldValue(weekly, 'ten');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(daily));
  expect(reportedError(daily)).toContain('positive decimals');
  expect(reportedError(weekly)).toContain('positive decimals');
  expect(reportedError(monthly)).toBeUndefined();
  expect(writes).not.toHaveBeenCalled();

  setFieldValue(daily, ' 10 ');
  setFieldValue(weekly, '');
  setFieldValue(monthly, '20');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(monthly));
  expect(reportedError(monthly)).toBe('This cap is too low.');
  expect(reportedError(daily)).toBeUndefined();
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
  expect(writes).toHaveBeenCalledExactlyOnceWith({
    policy: {
      daily_cost_limit: '10',
      weekly_cost_limit: null,
      monthly_cost_limit: '20',
      cost_basis: 'cost',
      enforcement_mode: 'hard'
    }
  });
});

it('saves soft enforcement mode and syncs inline threshold alerts on save', async () => {
  const budgetWrites = vi.fn();
  const ruleCreates = vi.fn();
  const ruleUpdates = vi.fn();
  const ruleDeletes = vi.fn();
  const destinations = [
    { id: 'dest-1', name: 'Slack #finops', type: 'slack', project_id: 'project', etag: 'd1' },
    { id: 'dest-2', name: 'PagerDuty', type: 'pagerduty', project_id: 'project', etag: 'd2' }
  ];
  const rules = [
    {
      id: 'rule-existing',
      name: 'Project budget monthly 80% alert',
      event: 'budget.threshold',
      project_id: 'project',
      subject_kind: 'project',
      subject_id: 'project',
      window_kind: 'month',
      threshold_percent: 80,
      destination_id: 'dest-1',
      destination_name: 'Slack #finops',
      enabled: true,
      etag: 'r1'
    }
  ];

  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/projects/project/budget') {
        return json({
          ...budget,
          subject_id: 'project',
          policy: {
            daily_cost_limit: null,
            weekly_cost_limit: null,
            monthly_cost_limit: '100',
            cost_basis: 'cost',
            enforcement_mode: 'hard'
          }
        });
      }
      if (request.method === 'GET' && path === '/api/v1/notifications/rules') return json({ items: rules });
      if (request.method === 'GET' && path === '/api/v1/notifications/destinations')
        return json({ items: destinations });
      if (request.method === 'PUT' && path === '/api/v1/projects/project/budget') {
        const body = await request.json();
        budgetWrites(body);
        return json({ ...budget, subject_id: 'project', etag: 'updated', policy: body.policy });
      }
      if (request.method === 'POST' && path === '/api/v1/notifications/rules') {
        const body = await request.json();
        ruleCreates(body);
        return json({ ...rules[0], id: 'rule-new', ...body, etag: 'r-new' }, 201);
      }
      if (request.method === 'PATCH' && path === '/api/v1/notifications/rules/rule-existing') {
        const body = await request.json();
        ruleUpdates(body);
        return json({ ...rules[0], ...body, etag: 'r1-updated' });
      }
      if (request.method === 'DELETE' && path === '/api/v1/notifications/rules/rule-existing') {
        ruleDeletes(path);
        return new Response(null, { status: 204 });
      }
      return json({ items: [] });
    },
    ['read', 'configure', 'settings']
  );

  const { target } = mountWithState(AggregateBudgetPanel, { projectId: 'project' }, { attach: true });
  const modeSelect = await eventually(() => findControl(target, 'Enforcement mode', HTMLSelectElement));
  setFieldValue(modeSelect, 'soft', 'change');
  await eventually(() => expect(target.textContent).toContain('Soft cap active'));

  // Wait for existing inline threshold alert to render, then add a second alert.
  await eventually(() => expect(target.querySelectorAll('[data-alert-row]')).toHaveLength(1));
  const addButton = [...target.querySelectorAll('button')].find((b) => b.textContent?.includes('Add alert'))!;
  addButton.click();
  await eventually(() => expect(target.querySelectorAll('[data-alert-row]')).toHaveLength(2));

  const secondRow = target.querySelectorAll('[data-alert-row]')[1];
  const thresholdInput = secondRow.querySelector<HTMLInputElement>('input')!;
  setFieldValue(thresholdInput, '100');

  submitForm(target);
  await eventually(() => expect(budgetWrites).toHaveBeenCalledOnce());
  expect(budgetWrites.mock.calls[0][0].policy.enforcement_mode).toBe('soft');
  await eventually(() => expect(ruleCreates).toHaveBeenCalledOnce());
  expect(ruleCreates.mock.calls[0][0]).toMatchObject({
    event: 'budget.threshold',
    project_id: 'project',
    subject_kind: 'project',
    subject_id: 'project',
    window_kind: 'month',
    threshold_percent: 100,
    destination_id: 'dest-1'
  });
  expect(ruleUpdates).not.toHaveBeenCalled();
  expect(ruleDeletes).not.toHaveBeenCalled();
});

it('renders inline threshold alerts read-only when operator lacks notification write permission', async () => {
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/budgets/installation') {
        return json({ ...budget, subject_id: 'inst-id' });
      }
      if (request.method === 'GET' && path === '/api/v1/notifications/rules') {
        return json({
          items: [
            {
              id: 'rule-inst',
              name: 'Installation monthly 90% alert',
              event: 'budget.threshold',
              project_id: null,
              subject_kind: 'installation',
              subject_id: 'inst-id',
              window_kind: 'month',
              threshold_percent: 90,
              destination_id: 'dest-inst',
              destination_name: 'Ops Webhook',
              enabled: true,
              etag: 'r1'
            }
          ]
        });
      }
      if (request.method === 'GET' && path === '/api/v1/notifications/destinations') {
        return json({
          items: [{ id: 'dest-inst', name: 'Ops Webhook', type: 'webhook', project_id: null, etag: 'd1' }]
        });
      }
      return json({ items: [] });
    },
    // Has read + configure (can read notifications) but lacks 'settings' (required for installation-wide rule writes)
    ['read', 'configure']
  );

  const { target } = mountWithState(AggregateBudgetPanel, {}, { attach: true });
  await eventually(() => expect(target.textContent).toContain('90%'));
  expect(target.textContent).toContain('Ops Webhook');
  expect(target.textContent).toContain('Read-only');
  expect([...target.querySelectorAll('button')].some((b) => b.textContent?.includes('Add alert'))).toBe(false);
});
