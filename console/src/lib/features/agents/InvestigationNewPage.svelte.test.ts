import { expect, it, vi } from 'vitest';
import { projectKeys } from '#lib/domain/projects/projectKeys.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, managerMembership, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import InvestigationNewPage from './InvestigationNewPage.svelte';

vi.mock('$app/state', () => ({ page: { url: new URL('http://localhost/activity') } }));

it('only offers writable projects to an assigned operator', async () => {
  serve(
    routes({
      'GET /api/v1/project-memberships': {
        items: [
          { id: 'writable', name: 'Writable project', role: 'manager' },
          { id: 'read-only', name: 'Read-only project', role: 'viewer' }
        ]
      }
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
  await eventually(() => expect(target.querySelector('option[value="writable"]')).not.toBeNull());
  expect(target.querySelector('option[value="read-only"]')).toBeNull();
});

it('saves a draft for a cached project membership after a refresh fails', async () => {
  let failMemberships = false;
  const saved = vi.fn();
  serve(
    routes({
      'GET /api/v1/project-memberships': () =>
        failMemberships
          ? problem(503, 'Memberships unavailable')
          : managerMembership['GET /api/v1/project-memberships'],
      'POST /api/v1/investigations': async (request) => {
        saved(await request.json());
        return json({ id: 'new-investigation' });
      }
    }),
    ['read', 'configure']
  );
  const { target, client } = mountWithState(
    InvestigationNewPage,
    {},
    { configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
  );
  await eventually(() => expect(target.querySelector('select option[value="project"]')).not.toBeNull());
  setFieldValue(findControl(target, 'Project', HTMLSelectElement), 'project');
  setFieldValue(findControl(target, 'Summary', HTMLTextAreaElement), 'Check a failed request');
  failMemberships = true;
  await client.refetchQueries({ queryKey: projectKeys.memberships });
  await eventually(() => expect(findButton(target, 'Retry memberships')).toBeDefined());
  expect(target.querySelector<HTMLButtonElement>('button[type=submit]')?.disabled).toBe(false);
  submitForm(target);
  await eventually(() =>
    expect(saved).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({ project_id: 'project', summary: 'Check a failed request' })
    )
  );
});

it('rejects inverted time and duration bounds before sending a request', async () => {
  const saved = vi.fn();
  serve(
    routes({
      ...managerMembership,
      'POST /api/v1/investigations': () => {
        saved();
        return json({ id: 'new-investigation' });
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(InvestigationNewPage, {}, { attach: true });
  await eventually(() => expect(target.querySelector('select option[value="project"]')).not.toBeNull());
  setFieldValue(findControl(target, 'Project', HTMLSelectElement), 'project');
  setFieldValue(findControl(target, 'From'), '2026-05-02T12:00');
  setFieldValue(findControl(target, 'To'), '2026-05-01T12:00');
  setFieldValue(findControl(target, 'Minimum duration (ms)'), '500');
  setFieldValue(findControl(target, 'Maximum duration (ms)'), '100');
  setFieldValue(findControl(target, 'Summary', HTMLTextAreaElement), 'Summary');

  submitForm(target);

  await eventually(() => {
    expect(target.textContent).toContain('Enter an end time on or after the start time.');
    expect(target.textContent).toContain('Maximum duration must be at least the minimum duration.');
  });
  expect(saved).not.toHaveBeenCalled();
});
