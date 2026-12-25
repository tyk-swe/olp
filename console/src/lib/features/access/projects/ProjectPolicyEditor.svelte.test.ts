import { getProjectRouteGroups, projectKeys, type ProjectRouteGroups } from '#lib/domain/projects/api.js';
import { expect, it } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton as clickTargetButton, findControl, mountWithState } from '#test/mount.js';
import GroupFields from '../route-groups/GroupFields.svelte';
import { groupError, groupForm, groupInput } from '../route-groups/policy';
import { putProjectResource } from './api';
import ProjectPolicyEditor from './ProjectPolicyEditor.svelte';

const projectId = '00000000-0000-4000-8000-000000000010';
const routeGroupsProps = {
  name: 'route groups',
  savedMessage: 'Route groups saved.',
  queryKey: projectKeys.routeGroups(projectId),
  fetch: (signal?: AbortSignal) => getProjectRouteGroups(projectId, signal),
  save: (etag: string, input: ReturnType<typeof groupInput>) =>
    putProjectResource<ProjectRouteGroups>('/api/v1/projects/{project_id}/route-groups', projectId, etag, {
      groups: input
    }),
  toForm: (doc?: ProjectRouteGroups) => groupForm(doc?.groups),
  toInput: groupInput,
  validate: groupError,
  fields: GroupFields,
  editable: true
};

it('shows why a policy did not load and loads it on retry', async () => {
  const unavailable = 'Route groups are unavailable.';
  let reachable = false;
  serve(
    routes({
      [`GET /api/v1/projects/${projectId}/route-groups`]: () =>
        reachable
          ? { groups: { chat: ['alpha'] }, etag: 'loaded' }
          : json({ title: 'Service Unavailable', status: 503, detail: unavailable }, 503)
    }),
    ['read']
  );
  const { target } = mountWithState(
    ProjectPolicyEditor<ProjectRouteGroups, ReturnType<typeof groupForm>, ReturnType<typeof groupInput>>,
    routeGroupsProps,
    { attach: true }
  );

  await eventually(() => expect(target.querySelector('[role="alert"]')?.textContent).toContain(unavailable));
  expect(target.querySelector('form')).toBeNull();

  reachable = true;
  clickTargetButton(target, 'Retry route groups');
  await eventually(() => expect(target.querySelector('[aria-label="Selected items"]')?.textContent).toContain('alpha'));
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
          : json({ title: 'Service Unavailable', status: 503, detail: unavailable }, 503),
      'GET /api/v1/routes': {
        items: [
          { id: 'r1', slug: 'alpha', latest_revision: { id: 'rev-1', revision: 1 } },
          { id: 'r2', slug: 'beta', latest_revision: { id: 'rev-2', revision: 1 } }
        ],
        next_cursor: null
      }
    }),
    ['read']
  );
  const { target, client } = mountWithState(
    ProjectPolicyEditor<ProjectRouteGroups, ReturnType<typeof groupForm>, ReturnType<typeof groupInput>>,
    routeGroupsProps,
    { attach: true }
  );
  const field = () => findControl(target, 'Member routes', HTMLInputElement);
  const chips = () => target.querySelector('[aria-label="Selected items"]')?.textContent ?? '';
  const alert = () => target.querySelector('[role="alert"]');
  await eventually(() => expect(chips()).toContain('alpha'));

  field().focus();
  const betaOption = await eventually(() => {
    const option = [...target.querySelectorAll<HTMLLIElement>('[role="option"]')].find((el) =>
      el.textContent?.includes('beta')
    );
    expect(option).toBeDefined();
    return option!;
  });
  betaOption.click();
  await eventually(() => expect(chips()).toContain('beta'));

  online = false;
  clickTargetButton(target, 'Reload saved policy');
  await eventually(() => expect(alert()?.textContent).toContain(unavailable));
  expect(chips()).toContain('beta');

  online = true;
  await client.invalidateQueries({ queryKey: projectKeys.routeGroups(projectId) });
  await eventually(() => expect(alert()).toBeNull());
  expect(chips()).toContain('beta');
});
