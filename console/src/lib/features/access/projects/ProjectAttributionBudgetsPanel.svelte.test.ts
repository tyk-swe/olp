import { expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ProjectAttributionBudgetsPanel from './ProjectAttributionBudgetsPanel.svelte';

const projectId = '00000000-0000-4000-8000-000000000042';

it('renders, validates, and saves rate-only, cost-only, and combined attribution entries', async () => {
  let savedPayload: unknown = null;
  let current = {
    budgets: { team: { core: { daily_cost_limit: '25', cost_basis: 'cost', enforcement_mode: 'hard' } } },
    usage: {},
    etag: 'ab-etag-1'
  };

  serve(
    routes({
      [`GET /api/v1/projects/${projectId}/attribution-budgets`]: () => current,
      [`PUT /api/v1/projects/${projectId}/attribution-budgets`]: async (request) => {
        const body = (await request.json()) as { budgets: typeof current.budgets };
        savedPayload = body;
        current = { budgets: body.budgets, usage: {}, etag: 'ab-etag-2' };
        return current;
      }
    }),
    ['read', 'manage_projects']
  );

  const { target } = mountWithState(ProjectAttributionBudgetsPanel, { projectId }, { attach: true });

  await eventually(() => {
    const labelInput = findControl(target, 'Attribution label') as HTMLInputElement | null;
    expect(labelInput?.value).toBe('team');
  });

  // Add a rate-only attribution entry (no cost cap).
  clickButton(target, 'Add attribution budget');
  await eventually(() => expect(target.querySelectorAll('.budget-pair').length).toBe(2));

  const rows = target.querySelectorAll('.budget-pair');
  const rateRow = rows[1] as HTMLElement;
  setFieldValue(findControl(rateRow, 'Attribution label') as HTMLInputElement, 'tenant');
  setFieldValue(findControl(rateRow, 'Attribution value') as HTMLInputElement, 'acme');
  setFieldValue(findControl(rateRow, 'Requests per minute') as HTMLInputElement, '60');
  setFieldValue(findControl(rateRow, 'Tokens per minute') as HTMLInputElement, '100000');
  setFieldValue(findControl(rateRow, 'Concurrent requests') as HTMLInputElement, '4');

  // Add a combined cost + base RPM + throttle entry.
  clickButton(target, 'Add attribution budget');
  await eventually(() => expect(target.querySelectorAll('.budget-pair').length).toBe(3));
  const combinedRow = target.querySelectorAll('.budget-pair')[2] as HTMLElement;
  setFieldValue(findControl(combinedRow, 'Attribution label') as HTMLInputElement, 'feature');
  setFieldValue(findControl(combinedRow, 'Attribution value') as HTMLInputElement, 'batch');
  setFieldValue(findControl(combinedRow, 'Requests per minute') as HTMLInputElement, '120');
  setFieldValue(findControl(combinedRow, 'Daily budget') as HTMLInputElement, '50');
  setFieldValue(findControl(combinedRow, 'Enforcement mode', HTMLSelectElement), 'throttle');
  await eventually(() => expect(findControl(combinedRow, 'Rate after exhaustion (%)')).toBeTruthy());
  setFieldValue(findControl(combinedRow, 'Rate after exhaustion (%)') as HTMLInputElement, '25');

  clickButton(target, 'Save attribution budgets');
  await eventually(() => expect(savedPayload).not.toBeNull());

  expect(savedPayload).toMatchObject({
    budgets: {
      team: { core: { daily_cost_limit: '25' } },
      tenant: {
        acme: { requests_per_minute: 60, tokens_per_minute: 100000, max_concurrency: 4, daily_cost_limit: null }
      },
      feature: {
        batch: { requests_per_minute: 120, daily_cost_limit: '50', enforcement_mode: 'throttle', throttle_percent: 25 }
      }
    }
  });
});
