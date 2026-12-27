import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { assertInvalidFieldLinkage } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, setFieldValue } from '#test/mount.js';
import SavedFilters from './SavedFilters.svelte';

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
    });

    // Select personal editable view and delete it.
    select.value = personalView.id;
    select.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(deleteBtn.disabled).toBe(false);
    deleteBtn.click();

    await eventually(() => {
      expect(requests.some((r) => r.method === 'DELETE' && r.path === `/api/v1/saved-views/${personalView.id}`)).toBe(
        true
      );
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
    });
  });

  it('marks conditional Project as required and links View name and Project validation errors to their controls', async () => {
    serve(
      async (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/saved-views') return json({ items: [] });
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

    // Switch visibility to Project (shared)
    const visibilitySelect = findControl(target, 'Visibility', HTMLSelectElement);
    setFieldValue(visibilitySelect, 'project');
    flushSync();

    // Conditional Project FormField renders required marker and sets required on EntityPicker combobox
    const projectLabel = [...target.querySelectorAll('label')].find((label) =>
      label.textContent?.trim().startsWith('Project')
    );
    expect(projectLabel?.querySelector('.required-marker')).not.toBeNull();
    const projectCombobox = target.querySelector<HTMLInputElement>('input[role="combobox"]')!;
    expect(projectCombobox).not.toBeNull();
    expect(projectCombobox.required).toBe(true);

    // Submitting with empty View name and empty Project links field errors to both controls
    const saveBtn = [...target.querySelectorAll('button')].find(
      (b) => b.textContent?.trim() === 'Save current filters'
    )!;
    saveBtn.click();
    flushSync();

    const nameInput = findControl(target, 'View name', HTMLInputElement);
    assertInvalidFieldLinkage(nameInput, 'Enter a view name.');
    assertInvalidFieldLinkage(projectCombobox, 'Choose a project for a project-shared view.');

    // Typing a view name clears its error while keeping the Project error
    setFieldValue(nameInput, 'Payments slice');
    flushSync();
    expect(nameInput.getAttribute('aria-invalid')).toBeNull();
    assertInvalidFieldLinkage(projectCombobox, 'Choose a project for a project-shared view.');
  });
});
