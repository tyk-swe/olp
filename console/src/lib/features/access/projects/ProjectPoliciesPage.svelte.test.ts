import { flushSync } from 'svelte';
import { assert, expect, it } from 'vitest';
import { projectKeys } from '#lib/domain/projects/projectKeys.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountWithState, setFieldValue } from '#test/mount.js';
import ProjectPoliciesPage from './ProjectPoliciesPage.svelte';

const projectId = '00000000-0000-4000-8000-000000000010';

it('keeps an unsaved policy edit when a later membership refresh fails', async () => {
  let reachable = true;
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (pathname === '/api/v1/project-memberships')
        return reachable
          ? json({
              items: [{ id: projectId, name: 'Atlas', role: 'manager' }]
            })
          : json({ title: 'Service Unavailable', status: 503 }, 503);
      if (pathname.endsWith('/route-groups'))
        return json({ groups: { chat: ['alpha'] }, etag: 'loaded' });
      return json({ title: 'Not Found', status: 404 }, 404);
    },
    ['read', 'keys']
  );
  const { target, client } = mountWithState(
    ProjectPoliciesPage,
    { projectId },
    {
      attach: true,
      configureClient: (client) =>
        client.setDefaultOptions({ queries: { retry: false } })
    }
  );
  const memberRoutes = () =>
    [...target.querySelectorAll('label')].find(
      (label) => label.textContent.trim() === 'Member routes'
    )?.control;
  await eventually(() =>
    assert.instanceOf(memberRoutes(), HTMLTextAreaElement)
  );
  const field = memberRoutes() as HTMLTextAreaElement;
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
    (request) => {
      const { pathname, searchParams } = new URL(request.url);
      if (pathname === '/api/v1/project-memberships')
        return json({
          items: [{ id: projectId, name: 'Atlas', role: 'manager' }]
        });
      if (pathname === `/api/v1/projects/${projectId}`)
        return json({ id: projectId, name: 'Atlas', etag: 'loaded' });
      if (pathname === `/api/v1/projects/${projectId}/members`) {
        if (!reachable)
          return json(
            { title: 'Service Unavailable', status: 503, detail: unavailable },
            503
          );
        return searchParams.get('cursor') === 'second'
          ? json({ items: [member('Robin Sample')] })
          : json({
              items: [member('Casey Example')],
              next_cursor: 'second'
            });
      }
      return json({ title: 'Not Found', status: 404 }, 404);
    },
    ['read', 'manage_projects']
  );
  const { target } = mountWithState(
    ProjectPoliciesPage,
    { projectId },
    {
      configureClient: (client) =>
        client.setDefaultOptions({ queries: { retry: false } })
    }
  );
  const members = () =>
    target.querySelector('section[aria-labelledby="project-members"]');

  await eventually(() =>
    expect(members()?.querySelector('[role="alert"]')?.textContent).toContain(
      unavailable
    )
  );
  reachable = true;
  clickButton(members()!, 'Try again');
  await eventually(() =>
    expect(members()?.querySelector('tbody')?.textContent).toContain(
      'Casey Example'
    )
  );

  clickButton(members()!, 'Next');
  await eventually(() =>
    expect(members()?.querySelector('tbody')?.textContent).toContain(
      'Robin Sample'
    )
  );
  clickButton(members()!, 'Previous');
  await eventually(() =>
    expect(members()?.querySelector('tbody')?.textContent).toContain(
      'Casey Example'
    )
  );
});
