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
      if (request.method === 'GET') {
        if (new URL(request.url).pathname.endsWith('/budget')) return json(budget);
        return json({ items: [] });
      }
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
      total_cost_limit: null,
      budget_duration: null,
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
  expect(modeSelect.value).toBe('soft');
  expect(target.querySelector('.budget-header')?.textContent).not.toContain('Soft cap');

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

it('commits budget ETag immediately on partial alert failure and skips stale PUT on retry', async () => {
  const budgetPutHeaders: string[] = [];
  const createdThresholds: number[] = [];
  const destinations = [
    { id: 'dest-1', name: 'Slack #finops', type: 'slack', project_id: 'project', etag: 'd1' },
    { id: 'dest-2', name: 'PagerDuty', type: 'pagerduty', project_id: 'project', etag: 'd2' }
  ];
  let currentEtag = 'etag-v1';
  let currentPolicy = {
    daily_cost_limit: null as string | null,
    weekly_cost_limit: null as string | null,
    monthly_cost_limit: '100' as string | null,
    cost_basis: 'cost',
    enforcement_mode: 'hard'
  };
  const rules: Array<Record<string, unknown>> = [];
  let failSecondAlert = true;

  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/projects/project/budget') {
        return json({ ...budget, subject_id: 'project', etag: currentEtag, policy: currentPolicy });
      }
      if (request.method === 'GET' && path === '/api/v1/notifications/rules') return json({ items: rules });
      if (request.method === 'GET' && path === '/api/v1/notifications/destinations') {
        return json({ items: destinations });
      }
      if (request.method === 'PUT' && path === '/api/v1/projects/project/budget') {
        const ifMatch = request.headers.get('If-Match') ?? '';
        budgetPutHeaders.push(ifMatch);
        if (ifMatch !== `"${currentEtag}"`) {
          return json(
            {
              type: 'https://openllmproxy.dev/problems/etag_mismatch',
              title: 'Precondition Failed',
              status: 412,
              detail: 'Budget changed since you loaded it.'
            },
            412
          );
        }
        const body = await request.json();
        currentPolicy = body.policy;
        currentEtag = `etag-v${budgetPutHeaders.length + 1}`;
        return json({ ...budget, subject_id: 'project', etag: currentEtag, policy: currentPolicy });
      }
      if (request.method === 'POST' && path === '/api/v1/notifications/rules') {
        const body = await request.json();
        createdThresholds.push(body.threshold_percent);
        if (body.threshold_percent === 95 && failSecondAlert) {
          return json(
            { title: 'Destination unavailable', status: 502, detail: 'PagerDuty rejected the webhook.' },
            502
          );
        }
        const created = {
          id: `rule-${rules.length + 1}`,
          name: body.name,
          event: 'budget.threshold',
          project_id: 'project',
          subject_kind: 'project',
          subject_id: 'project',
          window_kind: body.window_kind,
          threshold_percent: body.threshold_percent,
          destination_id: body.destination_id,
          destination_name: 'Slack #finops',
          enabled: true,
          etag: `r-${rules.length + 1}`
        };
        rules.push(created);
        return json(created, 201);
      }
      return json({ items: [] });
    },
    ['read', 'configure', 'settings']
  );

  const { target } = mountWithState(AggregateBudgetPanel, { projectId: 'project' }, { attach: true });
  const monthly = await eventually(() => findControl(target, 'Monthly cost limit (USD)'));
  setFieldValue(monthly, '250');

  const addButton = await eventually(() =>
    [...target.querySelectorAll('button')].find((b) => b.textContent?.includes('Add alert'))!
  );
  addButton.click();
  addButton.click();
  await eventually(() => expect(target.querySelectorAll('[data-alert-row]')).toHaveLength(2));

  const rows = target.querySelectorAll('[data-alert-row]');
  setFieldValue(rows[0].querySelector<HTMLInputElement>('input')!, '80');
  setFieldValue(rows[1].querySelector<HTMLInputElement>('input')!, '95');

  submitForm(target);

  // Budget saved and first alert succeeded, second alert failed.
  await eventually(() =>
    expect(target.querySelector('[data-error-summary]')?.textContent).toContain('Project budget saved')
  );
  expect(target.querySelector('[data-error-summary]')?.textContent).toContain('PagerDuty rejected the webhook.');
  const secondInput = target.querySelectorAll('[data-alert-row]')[1].querySelector<HTMLInputElement>('input')!;
  expect(reportedError(secondInput)).toBe('PagerDuty rejected the webhook.');
  expect(budgetPutHeaders).toEqual(['"etag-v1"']);
  expect(createdThresholds).toEqual([80, 95]);

  // Retry without editing the budget: PUT is skipped and only the failed alert is retried.
  failSecondAlert = false;
  submitForm(target);
  await eventually(() => expect(createdThresholds).toEqual([80, 95, 95]));
  await eventually(() => expect(target.querySelector('[data-error-summary]')).toBeNull());
  expect(budgetPutHeaders).toEqual(['"etag-v1"']);

  // Editing the budget afterwards sends the committed ETag (etag-v2), never the stale etag-v1.
  setFieldValue(monthly, '300');
  submitForm(target);
  await eventually(() => expect(budgetPutHeaders).toEqual(['"etag-v1"', '"etag-v2"']));
});

it('shows alert query load error details and retries failed alert queries', async () => {
  let failRules = true;
  let rulesFetches = 0;
  let releaseRetry: (() => void) | null = null;

  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/projects/project/budget') {
        return json({ ...budget, subject_id: 'project' });
      }
      if (request.method === 'GET' && path === '/api/v1/notifications/rules') {
        rulesFetches += 1;
        if (failRules) {
          return json({ title: 'Service unavailable', status: 500, detail: 'Notification store offline.' }, 500);
        }
        await new Promise<void>((resolve) => {
          releaseRetry = resolve;
        });
        return json({
          items: [
            {
              id: 'rule-1',
              name: 'Project monthly 80% alert',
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
          ]
        });
      }
      if (request.method === 'GET' && path === '/api/v1/notifications/destinations') {
        return json({
          items: [{ id: 'dest-1', name: 'Slack #finops', type: 'slack', project_id: 'project', etag: 'd1' }]
        });
      }
      return json({ items: [] });
    },
    ['read', 'configure', 'settings']
  );

  const { target } = mountWithState(AggregateBudgetPanel, { projectId: 'project' }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Notification store offline.'));
  const retryButton = [...target.querySelectorAll('button')].find((b) => b.textContent?.includes('Retry alerts'))!;
  expect(retryButton).toBeDefined();

  failRules = false;
  retryButton.click();
  await eventually(() => expect(releaseRetry).not.toBeNull());
  expect(
    [...target.querySelectorAll('button')].some((b) => b.textContent?.includes('Retry alerts') && !b.disabled)
  ).toBe(false);
  releaseRetry!();
  await eventually(() => expect(target.querySelectorAll('[data-alert-row]')).toHaveLength(1));
  expect(target.textContent).not.toContain('Notification store offline.');
  expect(rulesFetches).toBeGreaterThanOrEqual(2);
});

it('reports actual aggregate enforcement independently from unsaved mode and lifetime cap edits', async () => {
  serve(
    (request) =>
      new URL(request.url).pathname.endsWith('/budget')
        ? json({
            ...budget,
            policy: { enforcement_mode: 'throttle', total_cost_limit: '20' },
            usage: {
              ...budget.usage,
              enforcement_mode: 'throttle',
              enforcement_state: 'throttled',
              applied_throttle_percent: 15,
              daily: { accrued: '4', rollover_adjustment: '-1.125' },
              weekly: { accrued: '3', rollover_adjustment: '0.00' },
              total: { limit: '20', accrued: '20', budget_duration: null, window_ends_at: '2100-01-01T00:00:00Z' }
            }
          })
        : json({ items: [], local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true }),
    ['read', 'configure']
  );
  const { target } = mountWithState(AggregateBudgetPanel, { projectId: 'project' }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Throttled · 15%'));
  setFieldValue(findControl(target, 'Enforcement mode', HTMLSelectElement), 'soft', 'change');
  expect(target.querySelector('.budget-header')?.textContent).toContain('Throttled · 15%');
  expect(target.textContent).toContain('Rollover debt $1.125');
  expect(target.textContent).not.toContain('Rollover credit');
  expect(target.textContent).toContain('20 USD accrued (lifetime)');
  expect(target.textContent).not.toMatch(/2099|2100/);
});

it('hides Reset spend when caller lacks reset permission', async () => {
  serve(
    (request) =>
      new URL(request.url).pathname === '/api/v1/projects/project/budget'
        ? json({
            policy: { daily_cost_limit: '25', monthly_cost_limit: '100', cost_basis: 'cost', enforcement_mode: 'hard' },
            etag: 'before-reset',
            subject_id: 'project',
            spend_reset_at: null,
            usage: {
              daily: { accrued: '12.5' },
              weekly: { accrued: '18.0' },
              monthly: { accrued: '42.0' },
              unpriced_attempts: 0
            }
          })
        : json({ items: [] }),
    ['read']
  );

  const { target } = mountWithState(AggregateBudgetPanel, { projectId: 'project', editable: true }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('12.5 USD accrued this day.'));
  expect([...target.querySelectorAll('button')].some((b) => b.textContent?.trim() === 'Reset spend')).toBe(false);
});

it('resets project budget spend after confirming in danger dialog and updates last reset timestamp', async () => {
  const resets = vi.fn<(request: Request) => void>();
  let resetDone = false;
  const resetAt = '2026-06-15T12:30:00Z';

  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/projects/project/budget') {
        return json({
          policy: { daily_cost_limit: '25', monthly_cost_limit: '100', cost_basis: 'cost', enforcement_mode: 'hard' },
          etag: resetDone ? 'after-reset' : 'before-reset',
          subject_id: 'project',
          spend_reset_at: resetDone ? resetAt : null,
          usage: {
            daily: { accrued: resetDone ? '0' : '12.5' },
            weekly: { accrued: resetDone ? '0' : '18.0' },
            monthly: { accrued: resetDone ? '0' : '42.0' },
            unpriced_attempts: 0
          }
        });
      }
      if (request.method === 'POST' && path === '/api/v1/projects/project/budget/reset-spend') {
        resets(request);
        resetDone = true;
        return json({
          id: 'project',
          etag: 'after-reset',
          spend_reset_at: resetAt,
          runtime_generation: { generation: 2 }
        });
      }
      return json({ items: [] });
    },
    ['read', 'keys']
  );

  const { target } = mountWithState(AggregateBudgetPanel, { projectId: 'project', editable: true }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('12.5 USD accrued this day.'));
  const resetBtn = [...target.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Reset spend')!;
  expect(resetBtn).toBeDefined();
  resetBtn.click();

  await eventually(() => {
    const dialog = target.querySelector('dialog');
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain('Reset project budget spend?');
  });
  const confirmBtn = [...target.querySelectorAll<HTMLButtonElement>('dialog button')].find(
    (b) => b.textContent?.trim() === 'Reset spend'
  )!;
  expect(confirmBtn).toBeDefined();
  confirmBtn.click();

  await eventually(() => expect(resets).toHaveBeenCalledOnce());
  expect(resets.mock.calls[0][0].headers.get('if-match')).toBe('"before-reset"');
  await eventually(() => expect(target.textContent).toContain('0 USD accrued this day.'));
  expect(target.textContent).toContain('Last reset');
});
