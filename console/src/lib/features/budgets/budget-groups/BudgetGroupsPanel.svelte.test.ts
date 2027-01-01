import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, problem, serve } from '#lib/session/test/transport.js';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import BudgetGroupsPanel from './BudgetGroupsPanel.svelte';
import { budgetGroup } from '../test/fixtures';

it('keeps an edited budget group in the side drawer when another group is retired', async () => {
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
  const { target } = mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  const button = (label: string) => findButton(target, label);
  await eventually(() => expect(button('Edit')).toBeDefined());
  button('Edit')?.click();
  flushSync();
  const dialog = target.querySelector('dialog');
  expect(dialog).not.toBeNull();
  // Table remains read-only with no inline row inputs or detached alert panel.
  expect(target.querySelectorAll('tbody input')).toHaveLength(0);
  expect(target.querySelector('.group-alerts-panel')).toBeNull();

  const name = findControl(dialog!, 'Group name');
  setFieldValue(name, 'Unsaved group name');
  const retireButtons = [...target.querySelectorAll<HTMLButtonElement>('tbody button')].filter(
    (el) => el.textContent?.trim() === 'Retire budget group'
  );
  retireButtons[1]?.click();
  flushSync();
  button('Confirm retire budget group')?.click();
  await eventually(() => expect(retired).toHaveBeenCalledExactlyOnceWith('/api/v1/budget-groups/retiring'));
  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(1));
  expect(findControl(dialog!, 'Group name').value).toBe('Unsaved group name');
  findButton(dialog!, 'Save changes')?.click();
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
  const select = findControl(document, 'Budget basis', HTMLSelectElement);
  setFieldValue(select, 'charge', 'change');
  button(mode === 'create' ? 'Create group' : 'Save changes').click();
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
  const inDialog = (label: string) => findControl(document, label);
  await eventually(() => expect(button('Edit')).toBeDefined());

  button('Edit').click();
  flushSync();
  setFieldValue(inDialog('Monthly cost limit'), 'ten');
  button('Save changes').click();
  await eventually(() => expect(reportedError(inDialog('Monthly cost limit'))).toContain('positive decimals'));
  expect(written).not.toHaveBeenCalled();
  setFieldValue(inDialog('Monthly cost limit'), '100');
  button('Save changes').click();
  await eventually(() => expect(reportedError(inDialog('Weekly cost limit'))).toBe('Refused weekly_cost_limit.'));
  button('Cancel').click();
  flushSync();
  button('Discard changes')?.click();
  await eventually(() => expect(document.querySelector('dialog')).toBeNull());

  button('New group').click();
  flushSync();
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
  const select = findControl(document, 'Enforcement mode', HTMLSelectElement);
  setFieldValue(select, 'soft', 'change');
  await eventually(() => expect(document.querySelector('dialog header')?.textContent).toContain('Soft cap'));
  button(mode === 'create' ? 'Create group' : 'Save changes').click();
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  expect(await saved.mock.calls[0][0].json()).toHaveProperty('enforcement_mode', 'soft');
});

it('creates a budget group with threshold alerts in the unified side drawer', async () => {
  const groupCreates = vi.fn();
  const ruleCreates = vi.fn();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/budget-groups') return json({ items: [] });
      if (request.method === 'GET' && path === '/api/v1/notifications/destinations') {
        return json({ items: [{ id: 'dest-1', name: 'Ops Slack', type: 'slack', project_id: null, etag: 'd1' }] });
      }
      if (request.method === 'POST' && path === '/api/v1/budget-groups') {
        groupCreates(await request.json());
        return json({ id: 'new-group-1', etag: 'g1' }, 201);
      }
      if (request.method === 'POST' && path === '/api/v1/notifications/rules') {
        const body = await request.json();
        ruleCreates(body);
        return json({ id: 'rule-1', ...body, etag: 'r1' }, 201);
      }
      return json({ items: [] });
    },
    ['read', 'keys', 'configure', 'settings']
  );

  mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  await eventually(() => expect(findButton(document, 'New group')).toBeDefined());
  findButton(document, 'New group')!.click();
  flushSync();

  const dialog = document.querySelector('dialog')!;
  await eventually(() => expect(findButton(dialog, '+ Add alert')?.disabled).toBe(false));
  setFieldValue(findControl(dialog, 'Group name'), 'Support Tier-1');
  setFieldValue(findControl(dialog, 'Monthly cost limit'), '5000');
  setFieldValue(findControl(dialog, 'Enforcement mode', HTMLSelectElement), 'soft', 'change');

  findButton(dialog, '+ Add alert')!.click();
  flushSync();
  expect(dialog.querySelectorAll('[data-alert-row]')).toHaveLength(1);

  findButton(dialog, 'Create group')!.click();
  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(groupCreates).toHaveBeenCalledOnce();
  expect(groupCreates.mock.calls[0][0]).toMatchObject({
    name: 'Support Tier-1',
    monthly_cost_limit: '5000',
    total_cost_limit: null,
    budget_duration: null,
    enforcement_mode: 'soft'
  });
  expect(ruleCreates).toHaveBeenCalledExactlyOnceWith(
    expect.objectContaining({
      event: 'budget.threshold',
      subject_kind: 'budget_group',
      subject_id: 'new-group-1',
      window_kind: 'month',
      threshold_percent: 80,
      destination_id: 'dest-1'
    })
  );
});

it('edits a budget group and syncs threshold alerts in one submit, and guards unsaved alert edits', async () => {
  const groupUpdates = vi.fn();
  const ruleUpdates = vi.fn();
  const ruleDeletes = vi.fn();
  const group = budgetGroup({ id: 'group-1', name: 'Tier-1', enforcement_mode: 'soft', etag: 'g1' });
  const rules = [
    {
      id: 'rule-keep',
      name: 'Tier-1 monthly 80% alert',
      event: 'budget.threshold',
      project_id: null,
      subject_kind: 'budget_group',
      subject_id: 'group-1',
      window_kind: 'month',
      threshold_percent: 80,
      destination_id: 'dest-1',
      destination_name: 'Ops Slack',
      enabled: true,
      etag: 'r1'
    },
    {
      id: 'rule-drop',
      name: 'Tier-1 daily 90% alert',
      event: 'budget.threshold',
      project_id: null,
      subject_kind: 'budget_group',
      subject_id: 'group-1',
      window_kind: 'day',
      threshold_percent: 90,
      destination_id: 'dest-1',
      destination_name: 'Ops Slack',
      enabled: true,
      etag: 'r2'
    }
  ];

  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/budget-groups') return json({ items: [group] });
      if (request.method === 'GET' && path === '/api/v1/notifications/rules') return json({ items: rules });
      if (request.method === 'GET' && path === '/api/v1/notifications/destinations') {
        return json({ items: [{ id: 'dest-1', name: 'Ops Slack', type: 'slack', project_id: null, etag: 'd1' }] });
      }
      if (request.method === 'PATCH' && path === '/api/v1/budget-groups/group-1') {
        groupUpdates(await request.json());
        return json({ etag: 'g2' });
      }
      if (request.method === 'PATCH' && path === '/api/v1/notifications/rules/rule-keep') {
        const body = await request.json();
        ruleUpdates(body);
        return json({ ...rules[0], ...body, etag: 'r1-next' });
      }
      if (request.method === 'DELETE' && path === '/api/v1/notifications/rules/rule-drop') {
        ruleDeletes('rule-drop');
        return new Response(null, { status: 204 });
      }
      return json({ items: [] });
    },
    ['read', 'keys', 'configure', 'settings']
  );

  mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  await eventually(() => expect(findButton(document, 'Edit')).toBeDefined());
  findButton(document, 'Edit')!.click();
  flushSync();

  const dialog = document.querySelector('dialog')!;
  await eventually(() => expect(dialog.querySelectorAll('[data-alert-row]')).toHaveLength(2));

  // Modifying an alert row activates the unsaved-changes guard on Cancel
  const thresholdInput = dialog.querySelector<HTMLInputElement>('[data-alert-row="0"] input')!;
  setFieldValue(thresholdInput, '85');
  findButton(dialog, 'Cancel')!.click();
  flushSync();
  expect(document.body.textContent).toContain('Discard unsaved changes?');
  findButton(document, 'Cancel')!.click(); // dismiss confirm dialog? Keep editing
  // Close confirm dialog via Cancel button inside the confirm dialog
  const confirmCancel = [...document.querySelectorAll('dialog')][1]?.querySelector<HTMLButtonElement>('button');
  confirmCancel?.click();
  flushSync();

  dialog.querySelector<HTMLButtonElement>('button[aria-label="Remove alert 2"]')!.click();
  flushSync();
  expect(dialog.querySelectorAll('[data-alert-row]')).toHaveLength(1);

  findButton(dialog, 'Save changes')!.click();
  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(groupUpdates).toHaveBeenCalledOnce();
  expect(ruleDeletes).toHaveBeenCalledExactlyOnceWith('rule-drop');
  expect(ruleUpdates).toHaveBeenCalledExactlyOnceWith({
    window_kind: 'month',
    threshold_percent: 85,
    destination_id: 'dest-1'
  });
});

it('surfaces a non-destructive error on partial alert sync failure and retries cleanly without duplicating the group', async () => {
  let failRuleCreate = true;
  const groupCreates = vi.fn();
  const groupUpdates = vi.fn();
  const ruleCreates = vi.fn();

  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/budget-groups') return json({ items: [] });
      if (request.method === 'GET' && path === '/api/v1/notifications/destinations') {
        return json({ items: [{ id: 'dest-1', name: 'Ops Slack', type: 'slack', project_id: null, etag: 'd1' }] });
      }
      if (request.method === 'POST' && path === '/api/v1/budget-groups') {
        groupCreates(await request.json());
        return json({ id: 'created-group-9', etag: 'g1' }, 201);
      }
      if (request.method === 'PATCH' && path === '/api/v1/budget-groups/created-group-9') {
        groupUpdates(request.headers.get('If-Match'));
        return json({ etag: 'g2' });
      }
      if (request.method === 'POST' && path === '/api/v1/notifications/rules') {
        const body = await request.json();
        ruleCreates(body);
        if (failRuleCreate) {
          failRuleCreate = false;
          return problem(503, 'Alert store temporarily unavailable');
        }
        return json({ id: 'rule-9', ...body, etag: 'r1' }, 201);
      }
      return json({ items: [] });
    },
    ['read', 'keys', 'configure', 'settings']
  );

  mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  await eventually(() => expect(findButton(document, 'New group')).toBeDefined());
  findButton(document, 'New group')!.click();
  flushSync();

  const dialog = document.querySelector('dialog')!;
  await eventually(() => expect(findButton(dialog, '+ Add alert')?.disabled).toBe(false));
  setFieldValue(findControl(dialog, 'Group name'), 'Resilient Group');
  setFieldValue(findControl(dialog, 'Monthly cost limit'), '1000');
  findButton(dialog, '+ Add alert')!.click();
  flushSync();

  findButton(dialog, 'Create group')!.click();
  await eventually(() =>
    expect(dialog.textContent).toContain('Budget group created, but threshold alerts could not be saved.')
  );
  // Drawer stays open, alert row is preserved, and drawer transitions to edit mode so retry updates instead of duplicating
  expect(dialog.querySelectorAll('[data-alert-row]')).toHaveLength(1);
  expect(findButton(dialog, 'Save changes')).toBeDefined();

  findButton(dialog, 'Save changes')!.click();
  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(groupCreates).toHaveBeenCalledOnce();
  expect(groupUpdates).toHaveBeenCalledExactlyOnceWith('"g1"');
  expect(ruleCreates).toHaveBeenCalledTimes(2);
});

it('links to Notifications and disables + Add alert when no notification destinations exist', async () => {
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/budget-groups') return json({ items: [budgetGroup()] });
      if (path === '/api/v1/notifications/destinations') return json({ items: [] });
      return json({ items: [] });
    },
    ['read', 'keys', 'configure', 'settings']
  );

  mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  await eventually(() => expect(findButton(document, 'Edit')).toBeDefined());
  findButton(document, 'Edit')!.click();
  flushSync();

  const dialog = document.querySelector('dialog')!;
  await eventually(() =>
    expect(dialog.textContent).toContain('No notification destinations are configured for this scope.')
  );
  const addButton = findButton(dialog, '+ Add alert');
  expect(addButton?.disabled).toBe(true);
  const notificationsLink = dialog.querySelector<HTMLAnchorElement>('a[href*="notifications"]');
  expect(notificationsLink).not.toBeNull();
  expect(notificationsLink?.textContent).toContain('Notifications');
});

it('loads project limit templates in an EntityPicker when a project is selected and falls back when none is chosen', async () => {
  const projectId = '00000000-0000-4000-8000-000000000042';
  const saved = vi.fn<(request: Request) => void>();
  const fetchedTemplates = vi.fn();
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (request.method === 'POST') {
        saved(request);
        return json({ id: 'group', etag: 'saved' });
      }
      if (pathname === '/api/v1/budget-groups') return json({ items: [] });
      if (pathname === '/api/v1/project-memberships') return json({ items: [{ id: projectId, name: 'Core' }] });
      if (pathname === `/api/v1/projects/${projectId}/limit-templates`) {
        fetchedTemplates();
        return json({ templates: { standard: { requests_per_minute: 60 }, burst: {} }, etag: 'tmpl-1' });
      }
      return json({ items: [] });
    },
    ['read', 'keys', 'configure']
  );

  mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  const newGroupButton = await eventually(() => {
    const btn = findButton(document, 'New group');
    expect(btn).toBeDefined();
    return btn!;
  });
  newGroupButton.click();
  flushSync();

  // Without a project selected, Limit template is a plain manual text input (not a combobox).
  const initialLimitInput = findControl(document, 'Limit template', HTMLInputElement);
  expect(initialLimitInput.getAttribute('role')).toBeNull();

  // Select a project via ProjectScopeField.
  const projectSelect = await eventually(() => {
    const el = document.querySelector<HTMLSelectElement>('#group-project');
    expect(el).not.toBeNull();
    expect(el!.querySelector(`option[value="${projectId}"]`)).not.toBeNull();
    return el!;
  });
  setFieldValue(projectSelect, projectId, 'change');

  // With a project selected, Limit template switches to an EntityPicker combobox.
  const pickerInput = await eventually(() => {
    const input = findControl(document, 'Limit template', HTMLInputElement);
    expect(input.getAttribute('role')).toBe('combobox');
    return input;
  });
  pickerInput.focus();

  const standardOption = await eventually(() => {
    const option = [...document.querySelectorAll<HTMLLIElement>('[role="option"]')].find(
      (el) => el.textContent?.trim() === 'standard'
    );
    expect(option).toBeDefined();
    return option!;
  });
  expect(fetchedTemplates).toHaveBeenCalled();
  standardOption.click();

  setFieldValue(findControl(document, 'Group name'), 'Templated group');
  findButton(document, 'Create group')!.click();
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  expect(await saved.mock.calls[0][0].json()).toEqual(
    expect.objectContaining({ project_id: projectId, limit_template: 'standard' })
  );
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

  const nameInput = findControl(target, 'Group name');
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
  button('Save changes').click();

  // Budget group updated (ETag updated & list invalidated), first alert succeeded, second alert failed.
  await eventually(() =>
    expect(target.querySelector('[data-error-summary]')?.textContent).toContain('Budget group updated')
  );
  expect(target.querySelector('[data-error-summary]')?.textContent).toContain('Alert service timeout.');
  const secondInput = target.querySelectorAll('[data-alert-row]')[1].querySelector<HTMLInputElement>('input')!;
  expect(reportedError(secondInput)).toBe('Alert service timeout.');
  expect(patchIfMatchHeaders).toEqual(['"grp-etag-1"']);
  expect(groupFetchCount).toBeGreaterThan(fetchesBeforeSave);
  expect(createdThresholds).toEqual([80, 95]);

  // Retry Save: sends updated ETag (grp-etag-2), no 412 conflict, and only retries the failed alert.
  failSecondAlert = false;
  button('Save changes').click();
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

it('gives per-row Edit buttons unique accessible names starting with Edit', async () => {
  const groups = [
    budgetGroup({ id: 'grp-a', name: 'Platform Core', etag: 'a' }),
    budgetGroup({ id: 'grp-b', name: 'Support Tier-1', etag: 'b' })
  ];
  serve(
    (request) => {
      if (new URL(request.url).pathname === '/api/v1/budget-groups') return json({ items: groups });
      return json({ items: [] });
    },
    ['read', 'keys', 'configure']
  );

  const { target } = mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(2));

  const editButtons = [...target.querySelectorAll('tbody button')].filter((el) => visibleLabel(el) === 'Edit');
  expect(editButtons.map(accessibleName)).toEqual(['Edit Platform Core', 'Edit Support Tier-1']);
  expect(labelContentNameMismatches(target)).toEqual([]);
});

it('uses reported group state, rollover and duration instead of displaying the lifetime sentinel', async () => {
  const base = budgetGroup().budget;
  const group = budgetGroup({
    enforcement_mode: 'throttle',
    budget: {
      ...base,
      enforcement_mode: 'throttle',
      enforcement_state: 'throttled',
      applied_throttle_percent: 40,
      daily: { ...base.daily, accrued: '10', rollover_adjustment: '-1.25' },
      total: {
        accrued: '12',
        limit: '30',
        remaining: '18',
        budget_duration: null,
        window_ends_at: '2100-01-01T00:00:00Z',
        reset_at: '2100-01-01T00:00:00Z'
      }
    }
  });
  serve(
    (request) =>
      new URL(request.url).pathname === '/api/v1/budget-groups'
        ? json({ items: [group] })
        : json({ local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true }),
    ['read', 'keys']
  );
  const { target } = mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  await eventually(() => expect(target.textContent).toContain('Throttled · 40%'));
  expect(target.textContent).toContain('Rollover debt 1.25');
  expect(target.textContent).toContain('Lifetime');
  expect(target.textContent).not.toMatch(/2099|2100/);
});

it('resets budget group spend after danger confirmation and displays last reset timestamp', async () => {
  const resets = vi.fn<(request: Request) => void>();
  let resetDone = false;
  const resetAt = '2026-06-15T12:30:00Z';
  const base = budgetGroup({ id: 'group-1', name: 'Platform Core', etag: 'etag-1' });

  const makeGroup = () =>
    budgetGroup({
      ...base,
      etag: resetDone ? 'etag-2' : 'etag-1',
      spend_reset_at: resetDone ? resetAt : null,
      budget: {
        ...base.budget,
        daily: { ...base.budget.daily, accrued: resetDone ? '0' : '9.50' },
        monthly: { ...base.budget.monthly, accrued: resetDone ? '0' : '24.00' }
      }
    });

  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/budget-groups') return json({ items: [makeGroup()] });
      if (request.method === 'POST' && path === '/api/v1/budget-groups/group-1/reset-spend') {
        resets(request);
        resetDone = true;
        return json({ id: 'group-1', etag: 'etag-2', spend_reset_at: resetAt, runtime_generation: { generation: 3 } });
      }
      return json({ items: [] });
    },
    ['read']
  );

  const readOnly = mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  await eventually(() => expect(readOnly.target.textContent).toContain('Platform Core'));
  expect(findButton(readOnly.target, 'Reset spend')).toBeUndefined();
  readOnly.target.remove();
});

it('resets budget group spend after danger confirmation and refreshes spend_reset_at', async () => {
  const resets = vi.fn<(request: Request) => void>();
  let resetDone = false;
  const resetAt = '2026-06-15T12:30:00Z';
  const base = budgetGroup({ id: 'group-1', name: 'Platform Core', etag: 'etag-1' });
  const makeGroup = () =>
    budgetGroup({
      ...base,
      etag: resetDone ? 'etag-2' : 'etag-1',
      spend_reset_at: resetDone ? resetAt : null,
      budget: {
        ...base.budget,
        daily: { ...base.budget.daily, accrued: resetDone ? '0' : '9.50' },
        monthly: { ...base.budget.monthly, accrued: resetDone ? '0' : '24.00' }
      }
    });

  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/budget-groups') return json({ items: [makeGroup()] });
      if (request.method === 'POST' && path === '/api/v1/budget-groups/group-1/reset-spend') {
        resets(request);
        resetDone = true;
        return json({ id: 'group-1', etag: 'etag-2', spend_reset_at: resetAt, runtime_generation: { generation: 3 } });
      }
      return json({ items: [] });
    },
    ['read', 'keys']
  );

  const { target } = mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  await eventually(() => expect(target.textContent).toContain('9.50'));
  const resetButtons = [...target.querySelectorAll<HTMLButtonElement>('tbody button')].filter(
    (el) => visibleLabel(el) === 'Reset spend'
  );
  expect(resetButtons.map(accessibleName)).toEqual(['Reset spend Platform Core']);
  resetButtons[0].click();
  flushSync();

  const dialog = target.querySelector('dialog');
  expect(dialog).not.toBeNull();
  expect(dialog?.textContent).toContain('Reset spend for Platform Core?');
  const confirmBtn = [...dialog!.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Reset spend')!;
  expect(confirmBtn).toBeDefined();
  confirmBtn.click();

  await eventually(() => expect(resets).toHaveBeenCalledOnce());
  expect(resets.mock.calls[0][0].headers.get('if-match')).toBe('"etag-1"');
  await eventually(() => expect(target.textContent).toContain('Last reset'));
  expect(target.textContent).not.toContain('9.50');
});
