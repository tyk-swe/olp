import { flushSync } from 'svelte';
import { expect, it } from 'vitest';
import { projectKeys } from '#lib/domain/projects/projectKeys.js';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ProjectPoliciesPage from './ProjectPoliciesPage.svelte';

const projectId = '00000000-0000-4000-8000-000000000010';

it('keeps an unsaved policy edit when a later membership refresh fails', async () => {
  let reachable = true;
  serve(
    routes({
      'GET /api/v1/project-memberships': () =>
        reachable
          ? { items: [{ id: projectId, name: 'Atlas', role: 'manager' }] }
          : problem(503, 'Service Unavailable'),
      [`GET /api/v1/projects/${projectId}/route-groups`]: { groups: { chat: ['alpha'] }, etag: 'loaded' },
      'GET /api/v1/projects/*': problem(404, 'Not Found'),
      'GET /api/v1/projects/*/*': problem(404, 'Not Found')
    }),
    ['read', 'keys']
  );
  const { target, client } = mountWithState(
    ProjectPoliciesPage,
    { projectId },
    { attach: true, configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
  );
  const memberRoutes = () => findControl(target, 'Member routes', HTMLTextAreaElement);
  await eventually(() => expect(memberRoutes().value).toBe('alpha'));
  const field = memberRoutes();
  setFieldValue(field, 'alpha, beta');

  reachable = false;
  await client.refetchQueries({ queryKey: projectKeys.memberships });
  await new Promise((resolve) => setTimeout(resolve));
  flushSync();

  expect(client.getQueryState(projectKeys.memberships)?.status).toBe('error');
  expect(field.isConnected).toBe(true);
  expect(field.value).toBe('alpha, beta');
});

it('reloads members that did not load and pages through them', async () => {
  const unavailable = 'Members are unavailable.';
  const member = (name: string) => ({
    user_id: name,
    display_name: name,
    email: 'member@example.test',
    project_role: 'viewer'
  });
  let reachable = false;
  serve(
    routes({
      'GET /api/v1/project-memberships': { items: [{ id: projectId, name: 'Atlas', role: 'manager' }] },
      [`GET /api/v1/projects/${projectId}`]: { id: projectId, name: 'Atlas', etag: 'loaded' },
      'GET /api/v1/projects/*': problem(404, 'Not Found'),
      [`GET /api/v1/projects/${projectId}/members`]: (request) => {
        if (!reachable) return json({ title: 'Service Unavailable', status: 503, detail: unavailable }, 503);
        return new URL(request.url).searchParams.get('cursor') === 'second'
          ? { items: [member('Robin Sample')] }
          : { items: [member('Casey Example')], next_cursor: 'second' };
      },
      'GET /api/v1/projects/*/*': problem(404, 'Not Found')
    }),
    ['read', 'manage_projects']
  );
  const { target } = mountWithState(
    ProjectPoliciesPage,
    { projectId },
    { configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
  );
  const members = () => target.querySelector('section[aria-labelledby="project-members"]');

  await eventually(() => expect(members()?.querySelector('[role="alert"]')?.textContent).toContain(unavailable));
  reachable = true;
  clickButton(members()!, 'Try again');
  await eventually(() => expect(members()?.querySelector('tbody')?.textContent).toContain('Casey Example'));

  clickButton(members()!, 'Next');
  await eventually(() => expect(members()?.querySelector('tbody')?.textContent).toContain('Robin Sample'));
  clickButton(members()!, 'Previous');
  await eventually(() => expect(members()?.querySelector('tbody')?.textContent).toContain('Casey Example'));
});
