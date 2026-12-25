import { afterEach, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import type { beforeNavigate } from '$app/navigation';
import { unsavedChangesPrompt } from '#lib/editing/unsavedChangesPrompt.svelte.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import { budgetGroup } from '../test/fixtures';

type BeforeNavigate = Parameters<Parameters<typeof beforeNavigate>[0]>[0];
const navGuards = vi.hoisted(() => [] as ((event: BeforeNavigate) => void)[]);
vi.mock('$app/navigation', () => ({
  beforeNavigate: (guard: (event: BeforeNavigate) => void) => navGuards.push(guard),
  goto: vi.fn(() => Promise.resolve())
}));

const { default: BudgetGroupsPanel } = await import('./BudgetGroupsPanel.svelte');

afterEach(() => {
  unsavedChangesPrompt.current?.finish(false);
  navGuards.length = 0;
});

function attemptNavigation(to: string) {
  const cancel = vi.fn();
  const event = {
    type: 'link',
    shallow: false,
    from: { url: new URL('/budgets', 'http://console.test') },
    to: { url: new URL(to, 'http://console.test') },
    cancel
  } as unknown as BeforeNavigate;
  navGuards.forEach((guard) => guard(event));
  return cancel;
}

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
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(true);
  await eventually(() => expect(findButton(document, 'New group')).toBeDefined());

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

it('guards row switches, cancel, and navigation when a budget group row or its threshold alerts are dirty', async () => {
  const groups = [
    budgetGroup({ id: 'group-1', name: 'Alpha group', etag: 'etag-1' }),
    budgetGroup({ id: 'group-2', name: 'Beta group', etag: 'etag-2' })
  ];
  const saved = vi.fn();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'PATCH') {
        saved(path);
        return json({ id: 'group-2', etag: 'etag-2-saved' });
      }
      if (path === '/api/v1/budget-groups') return json({ items: groups });
      if (path === '/api/v1/notifications/destinations') {
        return json({
          items: [{ id: 'dest-1', name: 'Ops webhook', type: 'webhook', project_id: null, enabled: true }]
        });
      }
      return json({ items: [] });
    },
    ['read', 'keys', 'configure', 'settings']
  );

  const { target } = mountWithState(BudgetGroupsPanel, undefined, { attach: true });
  const editButtons = () =>
    Array.from(target.querySelectorAll('button')).filter((btn) => btn.textContent?.trim() === 'Edit');
  await eventually(() => expect(editButtons()).toHaveLength(2));

  // Start editing first row; clean state allows navigation without prompting
  editButtons()[0]!.click();
  flushSync();
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();

  // Edit cost limit -> dirty
  const dailyInput = target.querySelector<HTMLInputElement>('[aria-label="Daily cost limit"]')!;
  setFieldValue(dailyInput, '25');
  flushSync();

  // Navigation is blocked with discard prompt
  const navCancel = attemptNavigation('/providers');
  expect(navCancel).toHaveBeenCalledOnce();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();

  // Clicking Edit on another row prompts; cancelling preserves active row draft
  editButtons()[0]!.click();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(target.querySelector<HTMLInputElement>('[aria-label="Group name"]')?.value).toBe('Alpha group');
  expect(target.querySelector<HTMLInputElement>('[aria-label="Daily cost limit"]')?.value).toBe('25');

  // Clicking Cancel prompts; cancelling keeps row open
  findButton(target, 'Cancel')!.click();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(target.querySelector<HTMLInputElement>('[aria-label="Group name"]')?.value).toBe('Alpha group');

  // Confirming row switch moves to Beta group cleanly
  editButtons()[0]!.click();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(true);
  await eventually(() =>
    expect(target.querySelector<HTMLInputElement>('[aria-label="Group name"]')?.value).toBe('Beta group')
  );
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();

  // Adding an inline threshold alert marks the row dirty
  const addAlertButton = await eventually(() => {
    const button = findButton(target, '+ Add alert');
    expect(button).toBeDefined();
    return button!;
  });
  addAlertButton.click();
  flushSync();

  expect(attemptNavigation('/providers')).toHaveBeenCalledOnce();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();

  // Clicking Cancel with dirty inline alerts prompts and confirming clears edit mode
  findButton(target, 'Cancel')!.click();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(true);
  await eventually(() => expect(target.querySelector('[aria-label="Group name"]')).toBeNull());
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();

  // Saving a dirty row clears edit state without opening a discard prompt
  editButtons()[1]!.click();
  flushSync();
  setFieldValue(target.querySelector<HTMLInputElement>('[aria-label="Daily cost limit"]')!, '50');
  findButton(target, 'Save')!.click();
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  expect(unsavedChangesPrompt.current).toBeNull();
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();
});
