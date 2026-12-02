import { expect, it, vi } from 'vitest';
import { projectKeys } from '#lib/domain/projects/projectKeys.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  findButton,
  mountWithState,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import InvestigationNewPage from './InvestigationNewPage.svelte';

vi.mock('$app/state', () => ({
  page: { url: new URL('http://localhost/activity') }
}));

it('only offers writable projects to an assigned operator', async () => {
  serve(
    () =>
      json({
        items: [
          { id: 'writable', name: 'Writable project', role: 'manager' },
          { id: 'read-only', name: 'Read-only project', role: 'viewer' }
        ]
      }),
    ['read', 'configure']
  );
  authLifecycle.establishSession({
    csrf_token: 'fixture-csrf',
    user: {
      id: 'operator',
      display_name: 'Operator',
      email: 'operator@example.test',
      access_scope: 'assigned',
      role: 'operator',
      operations: ['read', 'configure']
    }
  });
  const { target } = mountWithState(InvestigationNewPage);
  await eventually(() =>
    expect(target.querySelector('option[value="writable"]')).not.toBeNull()
  );
  expect(target.querySelector('option[value="read-only"]')).toBeNull();
});

it('saves a draft for a cached project membership after a refresh fails', async () => {
  let failMemberships = false;
  const saved = vi.fn();
  serve(
    async (request) => {
      if (new URL(request.url).pathname === '/api/v1/project-memberships')
        return failMemberships
          ? json({ title: 'Memberships unavailable', status: 503 }, 503)
          : json({
              items: [{ id: 'project', name: 'Project', role: 'manager' }]
            });
      if (
        new URL(request.url).pathname === '/api/v1/investigations' &&
        request.method === 'POST'
      ) {
        saved(await request.json());
        return json({ id: 'new-investigation' });
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );
  const { target, client } = mountWithState(
    InvestigationNewPage,
    {},
    {
      configureClient: (client) =>
        client.setDefaultOptions({ queries: { retry: false } })
    }
  );
  await eventually(() =>
    expect(
      target.querySelector('select option[value="project"]')
    ).not.toBeNull()
  );
  setFieldValue(
    target.querySelector<HTMLSelectElement>('select[name="project_id"]')!,
    'project'
  );
  setFieldValue(
    target.querySelector<HTMLTextAreaElement>('[name="summary"]')!,
    'Check a failed request'
  );
  failMemberships = true;
  await client.refetchQueries({ queryKey: projectKeys.memberships });
  await eventually(() =>
    expect(findButton(target, 'Retry memberships')).toBeDefined()
  );
  expect(
    target.querySelector<HTMLButtonElement>('button[type=submit]')?.disabled
  ).toBe(false);
  submitForm(target);
  await eventually(() =>
    expect(saved).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        project_id: 'project',
        summary: 'Check a failed request'
      })
    )
  );
});

it('rejects inverted time and duration bounds before sending a request', async () => {
  const saved = vi.fn();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/project-memberships')
        return json({
          items: [{ id: 'project', name: 'Project', role: 'manager' }]
        });
      if (path === '/api/v1/investigations' && request.method === 'POST') {
        saved();
        return json({ id: 'new-investigation' });
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(InvestigationNewPage, {}, { attach: true });
  await eventually(() =>
    expect(
      target.querySelector('select option[value="project"]')
    ).not.toBeNull()
  );
  setFieldValue(
    target.querySelector<HTMLSelectElement>('select[name="project_id"]')!,
    'project'
  );
  setFieldValue(
    target.querySelector<HTMLInputElement>('input[name="from"]')!,
    '2026-05-02T12:00'
  );
  setFieldValue(
    target.querySelector<HTMLInputElement>('input[name="to"]')!,
    '2026-05-01T12:00'
  );
  setFieldValue(
    target.querySelector<HTMLInputElement>('input[name="min_duration_ms"]')!,
    '500'
  );
  setFieldValue(
    target.querySelector<HTMLInputElement>('input[name="max_duration_ms"]')!,
    '100'
  );
  setFieldValue(
    target.querySelector<HTMLTextAreaElement>('[name="summary"]')!,
    'Summary'
  );

  submitForm(target);

  await eventually(() => {
    expect(target.textContent).toContain(
      'Enter an end time on or after the start time.'
    );
    expect(target.textContent).toContain(
      'Maximum duration must be at least the minimum duration.'
    );
  });
  expect(saved).not.toHaveBeenCalled();
});
