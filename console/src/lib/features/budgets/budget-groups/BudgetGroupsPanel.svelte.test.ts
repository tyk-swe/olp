import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import BudgetGroupsPanel from './BudgetGroupsPanel.svelte';
import { budgetGroup } from '../test/fixtures';

it('keeps an edited budget group when another group is retired', async () => {
  const retired = vi.fn();
  const saved = vi.fn<(request: Request) => void>();
  const groups = ['editing', 'retiring'].map((id) => budgetGroup({ id, name: id, etag: id }));
  serve(
    (request) => {
      if (request.method === 'DELETE') {
        retired(new URL(request.url).pathname);
        return new Response(null, { status: 204 });
      }
      if (request.method === 'PATCH') {
        saved(request);
        return json({ etag: 'saved' });
      }
      if (new URL(request.url).pathname === '/api/v1/auth/capabilities')
        return json({ local_login_enabled: true, oidc_login_enabled: false });
      if (new URL(request.url).pathname === '/api/v1/budget-groups')
        return json({ items: retired.mock.calls.length ? groups.slice(0, 1) : groups });
      return json({ items: [] });
    },
    ['read', 'keys', 'configure']
  );
  const { target } = mountWithState(BudgetGroupsPanel);
  const button = (label: string) => findButton(target, label);
  await eventually(() => expect(button('Edit')).toBeDefined());
  button('Edit')?.click();
  flushSync();
  const name = target.querySelector<HTMLInputElement>('[aria-label="Group name"]');
  expect(name).not.toBeNull();
  if (!name) return;
  setFieldValue(name, 'Unsaved group name');
  button('Retire budget group')?.click();
  flushSync();
  button('Confirm retire budget group')?.click();
  await eventually(() => expect(retired).toHaveBeenCalledExactlyOnceWith('/api/v1/budget-groups/retiring'));
  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(1));
  expect(target.querySelector<HTMLInputElement>('[aria-label="Group name"]')?.value).toBe('Unsaved group name');
  button('Save')?.click();
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  expect(new URL(saved.mock.calls[0][0].url).pathname).toBe('/api/v1/budget-groups/editing');
  expect(await saved.mock.calls[0][0].json()).toHaveProperty('name', 'Unsaved group name');
});

it.each(['create', 'edit'] as const)('saves the selected budget basis on %s', async (mode) => {
  const saved = vi.fn<(request: Request) => void>();
  const group = budgetGroup();
  serve(
    (request) => {
      if (request.method === 'POST' || request.method === 'PATCH') {
        saved(request);
        return json({ id: 'group', etag: 'saved' });
      }
      if (new URL(request.url).pathname === '/api/v1/budget-groups') return json({ items: [group] });
      return json({ items: [] });
    },
    ['read', 'keys', 'configure']
  );
  mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  const button = (label: string) => findButton(document, label)!;
  await eventually(() => expect(button('Edit')).toBeDefined());
  button(mode === 'create' ? 'New group' : 'Edit').click();
  flushSync();
  if (mode === 'create') {
    setFieldValue(findControl(document, 'Group name'), 'Created');
    setFieldValue(findControl(document, 'Daily cost limit'), '10');
  }
  const select = [...document.querySelectorAll('select')].find((control) =>
    control.querySelector('option[value="charge"]')
  )!;
  setFieldValue(select, 'charge', 'change');
  button(mode === 'create' ? 'Create group' : 'Save').click();
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  expect(await saved.mock.calls[0][0].json()).toHaveProperty('cost_basis', 'charge');
});

it('reports each refused limit at the input that holds it', async () => {
  const written = vi.fn();
  const group = budgetGroup();
  serve(
    (request) => {
      if (request.method !== 'GET') {
        written();
        const field = request.method === 'POST' ? 'name' : 'weekly_cost_limit';
        return json(
          {
            type: 'about:blank',
            title: 'Unprocessable Content',
            status: 422,
            detail: 'The request was refused.',
            errors: { [field]: [{ code: 'refused', message: `Refused ${field}.` }] }
          },
          422
        );
      }
      if (new URL(request.url).pathname === '/api/v1/budget-groups') return json({ items: [group] });
      return json({ items: [] });
    },
    ['read', 'keys', 'configure']
  );
  mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  const button = (label: string) => findButton(document, label)!;
  const inRow = (label: string) => document.querySelector<HTMLInputElement>(`[aria-label="${label}"]`)!;
  await eventually(() => expect(button('Edit')).toBeDefined());

  button('Edit').click();
  flushSync();
  setFieldValue(inRow('Monthly cost limit'), 'ten');
  button('Save').click();
  await eventually(() => expect(reportedError(inRow('Monthly cost limit'))).toContain('positive decimals'));
  expect(written).not.toHaveBeenCalled();
  setFieldValue(inRow('Monthly cost limit'), '100');
  button('Save').click();
  await eventually(() => expect(reportedError(inRow('Weekly cost limit'))).toBe('Refused weekly_cost_limit.'));
  button('Cancel').click();

  button('New group').click();
  flushSync();
  const inDialog = (label: string) => findControl(document, label);
  setFieldValue(inDialog('Group name'), 'Created');
  setFieldValue(inDialog('Requests per minute'), '  ');
  button('Create group').click();
  await eventually(() =>
    expect(document.querySelector('dialog [role="alert"]')?.textContent).toContain(
      'Set a limit or reference a project template.'
    )
  );
  expect(written).toHaveBeenCalledOnce();

  setFieldValue(inDialog('Requests per minute'), '1.5');
  setFieldValue(inDialog('Limit template'), 'shared');
  button('Create group').click();
  await eventually(() => expect(reportedError(inDialog('Requests per minute'))).toContain('positive whole numbers'));
  expect(reportedError(inDialog('Limit template'))).toBe('Choose a project and a valid template name.');
  expect(written).toHaveBeenCalledOnce();

  setFieldValue(inDialog('Requests per minute'), '2');
  setFieldValue(inDialog('Limit template'), '');
  button('Create group').click();
  await eventually(() => expect(reportedError(inDialog('Group name'))).toBe('Refused name.'));
});

it.each(['create', 'edit'] as const)('saves the selected enforcement mode on %s', async (mode) => {
  const saved = vi.fn<(request: Request) => void>();
  const group = budgetGroup();
  serve(
    (request) => {
      if (request.method === 'POST' || request.method === 'PATCH') {
        saved(request);
        return json({ id: 'group', etag: 'saved' });
      }
      if (new URL(request.url).pathname === '/api/v1/budget-groups') return json({ items: [group] });
      return json({ items: [] });
    },
    ['read', 'keys', 'configure']
  );
  mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  const button = (label: string) => findButton(document, label)!;
  await eventually(() => expect(button('Edit')).toBeDefined());
  button(mode === 'create' ? 'New group' : 'Edit').click();
  flushSync();
  if (mode === 'create') {
    setFieldValue(findControl(document, 'Group name'), 'Soft group');
    setFieldValue(findControl(document, 'Daily cost limit'), '10');
  }
  const select = [...document.querySelectorAll('select')].find((control) =>
    control.querySelector('option[value="soft"]')
  )!;
  setFieldValue(select, 'soft', 'change');
  button(mode === 'create' ? 'Create group' : 'Save').click();
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  expect(await saved.mock.calls[0][0].json()).toHaveProperty('enforcement_mode', 'soft');
});

it('updates group ETag immediately on partial alert failure so retry avoids ETag conflict', async () => {
  const patchIfMatchHeaders: string[] = [];
  const createdThresholds: number[] = [];
  let groupFetchCount = 0;
  let currentGroup = budgetGroup({ id: 'grp-1', name: 'Core', etag: 'grp-etag-1' });
  const destinations = [{ id: 'dest-1', name: 'Ops Webhook', type: 'webhook', project_id: null, etag: 'd1' }];
  const rules: Array<Record<string, unknown>> = [];
  let failSecondAlert = true;

  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/budget-groups') {
        groupFetchCount += 1;
        return json({ items: [currentGroup] });
      }
      if (request.method === 'GET' && path === '/api/v1/notifications/rules') return json({ items: rules });
      if (request.method === 'GET' && path === '/api/v1/notifications/destinations') {
        return json({ items: destinations });
      }
      if (request.method === 'PATCH' && path === '/api/v1/budget-groups/grp-1') {
        const ifMatch = request.headers.get('If-Match') ?? '';
        patchIfMatchHeaders.push(ifMatch);
        if (ifMatch !== `"${currentGroup.etag}"`) {
          return json(
            {
              type: 'https://openllmproxy.dev/problems/etag_mismatch',
              title: 'Precondition Failed',
              status: 412,
              detail: 'Budget group ETag mismatch.'
            },
            412
          );
        }
        const body = await request.json();
        const nextEtag = `grp-etag-${patchIfMatchHeaders.length + 1}`;
        currentGroup = { ...currentGroup, name: body.name, etag: nextEtag };
        return json({ etag: nextEtag });
      }
      if (request.method === 'POST' && path === '/api/v1/notifications/rules') {
        const body = await request.json();
        createdThresholds.push(body.threshold_percent);
        if (body.threshold_percent === 95 && failSecondAlert) {
          return json({ title: 'Upstream failed', status: 500, detail: 'Alert service timeout.' }, 500);
        }
        const created = {
          id: `rule-${rules.length + 1}`,
          name: body.name,
          event: 'budget.threshold',
          project_id: null,
          subject_kind: 'budget_group',
          subject_id: 'grp-1',
          window_kind: body.window_kind,
          threshold_percent: body.threshold_percent,
          destination_id: body.destination_id,
          destination_name: 'Ops Webhook',
          enabled: true,
          etag: `r-${rules.length + 1}`
        };
        rules.push(created);
        return json(created, 201);
      }
      return json({ items: [] });
    },
    ['read', 'keys', 'configure', 'settings']
  );

  const { target } = mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  const button = (label: string) => findButton(target, label)!;
  await eventually(() => expect(button('Edit')).toBeDefined());
  button('Edit').click();
  flushSync();

  const nameInput = target.querySelector<HTMLInputElement>('[aria-label="Group name"]')!;
  setFieldValue(nameInput, 'Core Renamed');

  const addButton = await eventually(() => {
    const found = [...target.querySelectorAll('button')].find((b) => b.textContent?.includes('Add alert'));
    expect(found).toBeDefined();
    return found!;
  });
  addButton.click();
  addButton.click();
  await eventually(() => expect(target.querySelectorAll('[data-alert-row]')).toHaveLength(2));

  const rows = target.querySelectorAll('[data-alert-row]');
  setFieldValue(rows[0].querySelector<HTMLInputElement>('input')!, '80');
  setFieldValue(rows[1].querySelector<HTMLInputElement>('input')!, '95');

  const fetchesBeforeSave = groupFetchCount;
  button('Save').click();

  // Budget group saved (ETag updated & list invalidated), first alert succeeded, second alert failed.
  await eventually(() =>
    expect(target.querySelector('[data-error-summary]')?.textContent).toContain('Budget group saved')
  );
  expect(target.querySelector('[data-error-summary]')?.textContent).toContain('Alert service timeout.');
  const secondInput = target.querySelectorAll('[data-alert-row]')[1].querySelector<HTMLInputElement>('input')!;
  expect(reportedError(secondInput)).toBe('Alert service timeout.');
  expect(patchIfMatchHeaders).toEqual(['"grp-etag-1"']);
  expect(groupFetchCount).toBeGreaterThan(fetchesBeforeSave);
  expect(createdThresholds).toEqual([80, 95]);

  // Retry Save: sends updated ETag (grp-etag-2), no 412 conflict, and only retries the failed alert.
  failSecondAlert = false;
  button('Save').click();
  await eventually(() => expect(createdThresholds).toEqual([80, 95, 95]));
  await eventually(() => expect(button('Edit')).toBeDefined());
  expect(patchIfMatchHeaders).toEqual(['"grp-etag-1"', '"grp-etag-2"']);
});

it('shows alert query error and retries when editing a budget group', async () => {
  let failDestinations = true;
  const group = budgetGroup({ id: 'grp-1', name: 'Core', etag: 'grp-etag-1' });

  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/budget-groups') return json({ items: [group] });
      if (request.method === 'GET' && path === '/api/v1/notifications/rules') return json({ items: [] });
      if (request.method === 'GET' && path === '/api/v1/notifications/destinations') {
        if (failDestinations) {
          return json({ title: 'Unavailable', status: 500, detail: 'Destinations service unreachable.' }, 500);
        }
        return json({ items: [{ id: 'dest-1', name: 'Ops Webhook', type: 'webhook', project_id: null, etag: 'd1' }] });
      }
      return json({ items: [] });
    },
    ['read', 'keys', 'configure', 'settings']
  );

  const { target } = mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  const button = (label: string) => findButton(target, label)!;
  await eventually(() => expect(button('Edit')).toBeDefined());
  button('Edit').click();
  flushSync();

  await eventually(() => expect(target.textContent).toContain('Destinations service unreachable.'));
  const retryButton = [...target.querySelectorAll('button')].find((b) => b.textContent?.includes('Retry alerts'))!;
  expect(retryButton).toBeDefined();

  failDestinations = false;
  retryButton.click();
  await eventually(() =>
    expect([...target.querySelectorAll('button')].some((b) => b.textContent?.includes('Add alert'))).toBe(true)
  );
  expect(target.textContent).not.toContain('Destinations service unreachable.');
});
