import { projectKeys } from '#lib/domain/projects/api.js';
import { expect, it } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton as clickTargetButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ProjectRouteGroupsPanel from './ProjectRouteGroupsPanel.svelte';

const projectId = '00000000-0000-4000-8000-000000000010';

it('shows why a policy did not load and loads it on retry', async () => {
  const unavailable = 'Route groups are unavailable.';
  let reachable = false;
  serve(
    routes({
      [`GET /api/v1/projects/${projectId}/route-groups`]: () =>
        reachable
          ? { groups: { chat: ['alpha'] }, etag: 'loaded' }
          : json({ title: 'Service Unavailable', status: 503, detail: unavailable }, 503)
    })
  );
  const { target } = mountWithState(ProjectRouteGroupsPanel, { projectId }, { attach: true });

  await eventually(() => expect(target.querySelector('[role="alert"]')?.textContent).toContain(unavailable));
  expect(target.querySelector('form')).toBeNull();

  reachable = true;
  clickTargetButton(target, 'Retry route groups');
  await eventually(() => expect(target.querySelector('textarea')?.value).toBe('alpha'));
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it('preserves the unsaved edit after a policy reload fails', async () => {
  let online = true;
  const unavailable = 'Route groups are unavailable.';
  serve(
    routes({
      [`GET /api/v1/projects/${projectId}/route-groups`]: () =>
        online
          ? { groups: { chat: ['alpha'] }, etag: 'loaded' }
          : json({ title: 'Service Unavailable', status: 503, detail: unavailable }, 503)
    })
  );
  const { target, client } = mountWithState(ProjectRouteGroupsPanel, { projectId }, { attach: true });
  const field = () => findControl(target, 'Member routes', HTMLTextAreaElement);
  const alert = () => target.querySelector('[role="alert"]');
  await eventually(() => expect(field().value).toBe('alpha'));
  setFieldValue(field(), 'beta');
  expect(field().value).toBe('beta');

  online = false;
  clickTargetButton(target, 'Reload saved policy');
  await eventually(() => expect(alert()?.textContent).toContain(unavailable));
  expect(field().value).toBe('beta');

  online = true;
  await client.invalidateQueries({ queryKey: projectKeys.routeGroups(projectId) });
  await eventually(() => expect(alert()).toBeNull());
  expect(field().value).toBe('beta');
});
