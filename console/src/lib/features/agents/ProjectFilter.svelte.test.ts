import { flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { projectKeys } from '#lib/domain/projects/api.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import InvestigationsPage from '#lib/features/agents/investigations/InvestigationsPage.svelte';
import RunsPage from '#lib/features/agents/activity/RunsPage.svelte';
import TasksPage from '#lib/features/agents/activity/TasksPage.svelte';

it.each([
  { name: 'runs', mount: () => mountWithState(RunsPage) },
  { name: 'tasks', mount: () => mountWithState(TasksPage) },
  { name: 'investigations', mount: () => mountWithState(InvestigationsPage) }
])('keeps the chosen $name project while the project list reloads', async ({ mount }) => {
  const memberships = () => json({ items: [{ id: 'project', name: 'Sample project' }] });
  const respond = vi.fn((): Response | Promise<Response> => memberships());
  const listed = vi.fn();
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname === '/api/v1/project-memberships') return respond();
    listed(url.searchParams.get('project_id'));
    return json({ items: [] });
  });
  const { target, client } = mount();
  const select = findControl(target, 'Project', HTMLSelectElement);
  await eventually(() => expect(select.options).toHaveLength(2));
  setFieldValue(select, 'project');
  submitForm(target);
  await eventually(() => expect(listed).toHaveBeenLastCalledWith('project'));

  const held = Promise.withResolvers<Response>();
  respond.mockImplementationOnce(() => held.promise);
  void client.refetchQueries({ queryKey: projectKeys.memberships });
  await eventually(() => expect(respond).toHaveBeenCalledTimes(2));
  flushSync();
  expect(select.options).toHaveLength(2);
  expect(select.value).toBe('project');
  held.resolve(json({ title: 'Projects are unavailable.' }, 503));

  await eventually(() => expect(target.textContent).toContain('Projects are unavailable.'));
  expect(select.options).toHaveLength(2);
  expect(select.value).toBe('project');

  const retry = [...target.querySelectorAll('button')].find((button) => button.textContent?.trim() === 'Retry');
  expect(retry).not.toBeUndefined();
  retry!.click();
  await eventually(() => expect(target.querySelector('[role="alert"]')).toBeNull());
});
