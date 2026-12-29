import { flushSync } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { toasts } from '#lib/components/toasts.svelte.js';
import { json, problem, serve } from '#lib/session/test/transport.js';
import '#test/dialog.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import SavedFilters from './SavedFilters.svelte';

afterEach(() => {
  toasts.clear();
  for (const dialog of document.querySelectorAll('dialog')) dialog.remove();
});

const projectId = '00000000-0000-4000-8000-000000000404';

const personalView = {
  id: '00000000-0000-4000-8000-000000000010',
  name: 'My personal slice',
  scope: 'usage',
  visibility: 'personal',
  owner_user_id: '00000000-0000-4000-8000-000000000001',
  can_edit: true,
  filters: {
    attributions: [
      { key: 'team', value: 'payments' },
      { key: 'env', value: 'prod' }
    ],
    attribution_match: 'any',
    dimension: 'route'
  },
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  etag: '"sv-1"'
};

const sharedView = {
  id: '00000000-0000-4000-8000-000000000011',
  name: 'Shared prod errors',
  scope: 'usage',
  visibility: 'installation',
  owner_user_id: '00000000-0000-4000-8000-000000000099',
  can_edit: false,
  filters: { attributions: [{ key: 'env', value: 'prod' }], attribution_match: 'all', dimension: 'model' },
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  etag: '"sv-2"'
};

const editableProjectView = {
  id: '00000000-0000-4000-8000-000000000013',
  name: 'Payments latency',
  scope: 'usage',
  visibility: 'project',
  project_id: projectId,
  owner_user_id: '00000000-0000-4000-8000-000000000001',
  can_edit: true,
  filters: { dimension: 'route' },
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  etag: '"sv-proj"'
};

const editableInstallationView = {
  id: '00000000-0000-4000-8000-000000000014',
  name: 'Org baseline',
  scope: 'usage',
  visibility: 'installation',
  owner_user_id: '00000000-0000-4000-8000-000000000001',
  can_edit: true,
  filters: { dimension: 'model' },
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  etag: '"sv-inst"'
};

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function openDialog(): HTMLDialogElement | null {
  return document.body.querySelector<HTMLDialogElement>('dialog[open]');
}

describe('SavedFilters', () => {
  it('loads Personal and Shared views from the API, applies, copies direct link, and creates/deletes views', async () => {
    const views = [personalView, sharedView];
    const requests: { method: string; path: string; body?: unknown }[] = [];

    serve(
      async (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/saved-views' && request.method === 'GET') {
          requests.push({ method: 'GET', path: url.pathname + url.search });
          return json({ items: views });
        }
        if (url.pathname === '/api/v1/saved-views' && request.method === 'POST') {
          const body = await request.json();
          requests.push({ method: 'POST', path: url.pathname, body });
          const created = {
            ...personalView,
            id: '00000000-0000-4000-8000-000000000012',
            name: body.name,
            visibility: body.visibility,
            project_id: body.project_id ?? undefined,
            filters: body.filters,
            etag: '"sv-3"'
          };
          views.push(created);
          return json(created, 201);
        }
        if (url.pathname.startsWith('/api/v1/saved-views/') && request.method === 'DELETE') {
          requests.push({ method: 'DELETE', path: url.pathname });
          return new Response(null, { status: 204 });
        }
        if (url.pathname === '/api/v1/project-memberships') {
          return json({ items: [{ id: projectId, name: 'Payments', role: 'manager' }] });
        }
        return json({ items: [] });
      },
      ['usage', 'read', 'configure']
    );

    const apply = vi.fn();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });

    const { target } = mountWithState(
      SavedFilters,
      {
        scope: 'usage',
        search: '?attribution=team%3Dpayments&attribution=env%3Dprod&attribution_match=any&dimension=route',
        apply
      },
      { attach: true }
    );

    target.querySelector('summary')?.click();
    flushSync();

    // Ensure the legacy tab-session-only notice is gone.
    expect(target.textContent).not.toContain('Saved for this tab session only.');

    // Wait for saved views to load into Personal and Shared optgroups.
    const select = await eventually(() => {
      const el = findControl(target, 'Saved view', HTMLSelectElement);
      const groups = [...el.querySelectorAll('optgroup')].map((g) => g.label);
      expect(groups).toEqual(['Personal', 'Shared']);
      return el;
    });

    // Select shared read-only view: Delete should stay disabled, Apply & Copy link enabled.
    select.value = sharedView.id;
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    const buttons = [...target.querySelectorAll('button')];
    const applyBtn = buttons.find((b) => b.textContent?.trim() === 'Apply view')!;
    const copyBtn = buttons.find((b) => b.textContent?.trim() === 'Copy link')!;
    const deleteBtn = buttons.find((b) => b.textContent?.trim() === 'Delete view')!;

    expect(applyBtn.disabled).toBe(false);
    expect(copyBtn.disabled).toBe(false);
    expect(deleteBtn.disabled).toBe(true);

    applyBtn.click();
    expect(apply).toHaveBeenCalledWith('?dimension=model&attribution=env%3Dprod');

    copyBtn.click();
    await eventually(() => {
      expect(writeText).toHaveBeenCalledTimes(1);
      expect(writeText.mock.calls[0][0]).toContain('dimension=model');
      expect(writeText.mock.calls[0][0]).toContain('attribution=env%3Dprod');
      expect(target.querySelector('[role="status"]')?.textContent?.trim()).toBe('Link copied');
    });

    // Select personal editable view, confirm deletion in the dialog, and delete it.
    select.value = personalView.id;
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(deleteBtn.disabled).toBe(false);
    deleteBtn.click();
    flushSync();

    const dialog = await eventually(() => {
      const el = openDialog();
      expect(el).not.toBeNull();
      return el!;
    });
    clickButton(dialog, 'Delete view');

    await eventually(() => {
      expect(requests.some((r) => r.method === 'DELETE' && r.path === `/api/v1/saved-views/${personalView.id}`)).toBe(
        true
      );
      expect(toasts.items.map((toast) => toast.message)).toContain('Deleted view “My personal slice”.');
    });

    // Save current multi-tag filters as a new view.
    const nameInput = findControl(target, 'View name');
    setFieldValue(nameInput, 'Payments OR Prod');
    const saveBtn = buttons.find((b) => b.textContent?.trim() === 'Save current filters')!;
    saveBtn.click();

    await eventually(() => {
      const post = requests.find((r) => r.method === 'POST' && r.path === '/api/v1/saved-views');
      expect(post).toBeDefined();
      expect(post?.body).toEqual({
        name: 'Payments OR Prod',
        scope: 'usage',
        visibility: 'personal',
        project_id: null,
        filters: {
          dimension: 'route',
          attributions: [
            { key: 'team', value: 'payments' },
            { key: 'env', value: 'prod' }
          ],
          attribution_match: 'any'
        }
      });
      expect(toasts.items.map((toast) => toast.message)).toContain('Saved view “Payments OR Prod”.');
    });
  });

  it('shows a loading placeholder while saved views are pending and an empty placeholder once loaded', async () => {
    const pendingList = deferred<Response>();

    serve(
      (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/saved-views' && request.method === 'GET') {
          return pendingList.promise;
        }
        return json({ items: [] });
      },
      ['usage', 'read']
    );

    const { target } = mountWithState(SavedFilters, { scope: 'usage', search: '', apply: vi.fn() }, { attach: true });
    target.querySelector('summary')?.click();
    flushSync();

    const select = findControl(target, 'Saved view', HTMLSelectElement);
    expect(select.disabled).toBe(true);
    expect(select.options[0]?.textContent?.trim()).toBe('Loading saved views...');

    pendingList.resolve(json({ items: [] }));

    await eventually(() => {
      expect(select.disabled).toBe(true);
      expect(select.options[0]?.textContent?.trim()).toBe('No saved views yet');
    });
  });

  it('shows an error placeholder with InlineQueryError Retry and recovers when refetch succeeds', async () => {
    let available = false;
    let getCount = 0;

    serve(
      (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/saved-views' && request.method === 'GET') {
          getCount += 1;
          return available ? json({ items: [personalView] }) : problem(503, 'Saved views service unavailable');
        }
        return json({ items: [] });
      },
      ['usage', 'read']
    );

    const { target } = mountWithState(SavedFilters, { scope: 'usage', search: '', apply: vi.fn() }, { attach: true });
    target.querySelector('summary')?.click();
    flushSync();

    const select = findControl(target, 'Saved view', HTMLSelectElement);

    await eventually(() => {
      expect(select.disabled).toBe(true);
      expect(select.options[0]?.textContent?.trim()).toBe('Unable to load saved views');
      const alert = target.querySelector('.inline-query-error[role="alert"]');
      expect(alert?.textContent).toContain('Saved views service unavailable');
      expect(findButton(target, 'Retry')).toBeDefined();
    });
    expect(target.querySelectorAll('[role="alert"]')).toHaveLength(1);
    expect(getCount).toBe(1);

    available = true;
    clickButton(target, 'Retry');

    await eventually(() => {
      expect(getCount).toBe(2);
      expect(target.querySelector('.inline-query-error')).toBeNull();
      expect(select.disabled).toBe(false);
      expect(select.options[0]?.textContent?.trim()).toBe('Choose a view');
      expect(select.textContent).toContain(personalView.name);
    });
  });

  it('gates deletion behind ConfirmDialog for personal and shared views and deletes the captured target', async () => {
    const deletes: { path: string; ifMatch: string | null }[] = [];

    serve(
      (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/saved-views' && request.method === 'GET') {
          return json({ items: [personalView, editableProjectView, editableInstallationView] });
        }
        if (url.pathname.startsWith('/api/v1/saved-views/') && request.method === 'DELETE') {
          deletes.push({ path: url.pathname, ifMatch: request.headers.get('If-Match') });
          return new Response(null, { status: 204 });
        }
        return json({ items: [] });
      },
      ['usage', 'read', 'configure']
    );

    const { target } = mountWithState(SavedFilters, { scope: 'usage', search: '', apply: vi.fn() }, { attach: true });
    target.querySelector('summary')?.click();
    flushSync();

    const select = await eventually(() => {
      const el = findControl(target, 'Saved view', HTMLSelectElement);
      expect(el.disabled).toBe(false);
      return el;
    });

    // Project-shared view: verify shared-impact warning and cancel leaves view intact.
    select.value = editableProjectView.id;
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    clickButton(target, 'Delete view');

    const projectDialog = await eventually(() => {
      const el = openDialog();
      expect(el).not.toBeNull();
      return el!;
    });
    expect(projectDialog.textContent).toContain(editableProjectView.name);
    expect(projectDialog.textContent).toMatch(/project/i);
    expect(projectDialog.textContent).toMatch(/other project members/i);
    expect(findButton(projectDialog, 'Delete view')?.classList.contains('button-danger')).toBe(true);

    clickButton(projectDialog, 'Cancel');
    await eventually(() => expect(openDialog()).toBeNull());
    expect(deletes).toHaveLength(0);
    expect(select.value).toBe(editableProjectView.id);

    // Installation-shared view: change selection while dialog is open and verify captured target is deleted.
    select.value = editableInstallationView.id;
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    clickButton(target, 'Delete view');

    const installDialog = await eventually(() => {
      const el = openDialog();
      expect(el).not.toBeNull();
      return el!;
    });
    expect(installDialog.textContent).toContain(editableInstallationView.name);
    expect(installDialog.textContent).toMatch(/installation/i);
    expect(installDialog.textContent).toMatch(/all operators/i);
    expect(findButton(installDialog, 'Delete view')?.classList.contains('button-danger')).toBe(true);

    // Mutate selection before confirming to verify the pre-captured target is deleted.
    select.value = personalView.id;
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    clickButton(installDialog, 'Delete view');

    await eventually(() => {
      expect(deletes).toEqual([
        { path: `/api/v1/saved-views/${editableInstallationView.id}`, ifMatch: editableInstallationView.etag }
      ]);
      expect(toasts.items.map((toast) => toast.message)).toContain(`Deleted view “${editableInstallationView.name}”.`);
    });
    expect(select.value).toBe(personalView.id);

    // Personal view: confirm personal wording and delete.
    clickButton(target, 'Delete view');
    const personalDialog = await eventually(() => {
      const el = openDialog();
      expect(el).not.toBeNull();
      return el!;
    });
    expect(personalDialog.textContent).toContain(personalView.name);
    expect(personalDialog.textContent).toMatch(/personal/i);
    expect(findButton(personalDialog, 'Delete view')?.classList.contains('button-danger')).toBe(true);

    clickButton(personalDialog, 'Delete view');

    await eventually(() => {
      expect(deletes).toHaveLength(2);
      expect(deletes[1]).toEqual({ path: `/api/v1/saved-views/${personalView.id}`, ifMatch: personalView.etag });
    });
  });

  it('disables save inputs and sends only one POST request on repeated Enter submits while saving', async () => {
    const pendingCreate = deferred<Response>();
    let postCount = 0;

    serve(
      async (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/saved-views' && request.method === 'GET') {
          return json({ items: [personalView] });
        }
        if (url.pathname === '/api/v1/saved-views' && request.method === 'POST') {
          postCount += 1;
          await request.json();
          return pendingCreate.promise;
        }
        if (url.pathname === '/api/v1/project-memberships') {
          return json({ items: [{ id: projectId, name: 'Payments', role: 'manager' }] });
        }
        return json({ items: [] });
      },
      ['usage', 'read', 'configure']
    );

    const { target } = mountWithState(
      SavedFilters,
      { scope: 'usage', search: '?dimension=route', apply: vi.fn() },
      { attach: true }
    );
    target.querySelector('summary')?.click();
    flushSync();

    await eventually(() => {
      expect(findControl(target, 'Saved view', HTMLSelectElement).disabled).toBe(false);
    });

    const nameInput = findControl(target, 'View name', HTMLInputElement);
    const visibilitySelect = findControl(target, 'Visibility', HTMLSelectElement);
    setFieldValue(nameInput, 'Payments errors');
    visibilitySelect.value = 'project';
    visibilitySelect.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    // Select a project via EntityPicker so project-shared save passes validation.
    const projectInput = findControl(target, 'Project', HTMLInputElement);
    projectInput.focus();
    projectInput.click();
    flushSync();

    const projectOption = await eventually(() => {
      const option = [...target.querySelectorAll<HTMLElement>('[role="option"]')].find((el) =>
        el.textContent?.includes('Payments')
      );
      expect(option).toBeDefined();
      return option!;
    });
    projectOption.click();
    flushSync();

    const form = target.querySelector('form')!;
    const submitBtn = findButton(target, 'Save current filters')!;

    // Trigger repeated Enter-driven form submissions while the first POST is still in flight.
    nameInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();

    await eventually(() => {
      expect(postCount).toBe(1);
      expect(nameInput.disabled).toBe(true);
      expect(visibilitySelect.disabled).toBe(true);
      expect(findControl(target, 'Project', HTMLInputElement).disabled).toBe(true);
      expect(submitBtn.getAttribute('aria-busy')).toBe('true');
    });

    // Additional Enter presses / submits while pending must be ignored.
    nameInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();

    expect(postCount).toBe(1);

    pendingCreate.resolve(
      json({ ...editableProjectView, id: '00000000-0000-4000-8000-000000000015', name: 'Payments errors' }, 201)
    );

    await eventually(() => {
      expect(nameInput.disabled).toBe(false);
      expect(visibilitySelect.disabled).toBe(false);
      expect(findControl(target, 'Project', HTMLInputElement).disabled).toBe(false);
      expect(submitBtn.getAttribute('aria-busy')).toBeNull();
      expect(toasts.items.map((toast) => toast.message)).toContain('Saved view “Payments errors”.');
    });
    expect(postCount).toBe(1);
  });
});
