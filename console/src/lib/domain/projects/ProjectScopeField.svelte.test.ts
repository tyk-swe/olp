import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { assert, expect, it, onTestFinished } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  mountState,
  mountWithState,
  setFieldValue
} from '#test/mount.js';
import ProjectScopeField from './ProjectScopeField.svelte';

it('offers the current memberships to a field opened after they were first read', async () => {
  let names = ['Atlas'];
  serve(
    (request) => {
      route(request, 'GET', '/api/v1/project-memberships');
      return json({
        items: names.map((name) => ({ id: name, name, role: 'manager' }))
      });
    },
    ['read']
  );
  const { value: openField } = mountState(
    () => {
      const context = getAllContexts();
      return () => {
        const target = document.createElement('div');
        const field = mount(ProjectScopeField, {
          target,
          props: { value: '', unassigned: false },
          context
        });
        onTestFinished(() => unmount(field));
        return () =>
          [...target.querySelectorAll('option')].map((option) =>
            option.textContent?.trim()
          );
      };
    },
    {
      configureClient: (client) =>
        client.setDefaultOptions({ queries: { staleTime: Infinity } })
    }
  );

  const first = openField();
  await eventually(() => expect(first()).toEqual(['Atlas']));

  names = ['Atlas', 'Beacon'];
  const second = openField();

  await eventually(() => expect(second()).toEqual(['Atlas', 'Beacon']));
});

it('keeps the chosen project selectable when a later refresh fails', async () => {
  let reachable = false;
  serve(
    (request) => {
      route(request, 'GET', '/api/v1/project-memberships');
      return reachable
        ? json({
            items: ['Atlas', 'Beacon'].map((name) => ({
              id: name,
              name,
              role: 'manager'
            }))
          })
        : json({ title: 'Unavailable', status: 500 }, 500);
    },
    ['read']
  );
  const { target, client } = mountWithState(
    ProjectScopeField,
    { value: '', unassigned: false },
    {
      configureClient: (queries) =>
        queries.setDefaultOptions({ queries: { retry: false } })
    }
  );
  await eventually(() => assert.isDefined(findButton(target, 'Retry')));
  reachable = true;
  clickButton(target, 'Retry');
  const select = await eventually(() => {
    const found = target.querySelector('select');
    expect(found?.options).toHaveLength(2);
    return found!;
  });
  setFieldValue(select, 'Beacon');

  reachable = false;
  await client.refetchQueries();
  flushSync();

  expect(target.querySelector('select')?.value).toBe('Beacon');
  expect(target.querySelector('[role="alert"]')).toBeNull();
});
