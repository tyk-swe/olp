import { flushSync } from 'svelte';
import { assert, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import ProjectScopeField from './ProjectScopeField.svelte';

it('keeps the chosen project selectable when a later refresh fails', async () => {
  let reachable = false;
  serve(
    (request) => {
      route(request, 'GET', '/api/v1/project-memberships');
      return reachable
        ? json({ items: ['Atlas', 'Beacon'].map((name) => ({ id: name, name, role: 'manager' })) })
        : json({ title: 'Unavailable', status: 500 }, 500);
    },
    ['read']
  );
  const { target, client } = mountWithState(ProjectScopeField, { value: '', unassigned: false });
  await eventually(() => {
    assert.isDefined(findButton(target, 'Retry'));
    expect(target.querySelector('[role="alert"]')?.textContent?.trim()).toBe('Projects are unavailable.');
  });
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

it('offers Installation-wide and binds the selected project value', async () => {
  serve(
    (request) => {
      route(request, 'GET', '/api/v1/project-memberships');
      return json({ items: ['Atlas', 'Beacon'].map((name) => ({ id: name, name, role: 'manager' })) });
    },
    ['read']
  );
  let boundValue = '';
  const { target } = mountWithState(ProjectScopeField, {
    get value() {
      return boundValue;
    },
    set value(next: string) {
      boundValue = next;
    },
    unassigned: true
  });
  const select = await eventually(() => {
    const found = target.querySelector('select');
    expect(found?.options).toHaveLength(3);
    return found!;
  });

  expect(Array.from(select.options, (option) => ({ value: option.value, label: option.textContent?.trim() }))).toEqual([
    { value: '', label: 'Installation-wide' },
    { value: 'Atlas', label: 'Atlas' },
    { value: 'Beacon', label: 'Beacon' }
  ]);
  expect(select.value).toBe('');
  expect(boundValue).toBe('');

  setFieldValue(select, 'Atlas');
  expect(select.value).toBe('Atlas');
  expect(boundValue).toBe('Atlas');

  setFieldValue(select, '');
  expect(select.value).toBe('');
  expect(boundValue).toBe('');
});

it('renders a non-control label during pending and error states, then links label to select when loaded', async () => {
  let resolveFetch!: (response: Response) => void;
  let shouldFail = true;
  serve(
    (request) => {
      route(request, 'GET', '/api/v1/project-memberships');
      if (shouldFail) {
        return new Promise<Response>((resolve) => {
          resolveFetch = resolve;
        });
      }
      return json({ items: [{ id: 'atlas', name: 'Atlas', role: 'manager' }] });
    },
    ['read']
  );

  const { target } = mountWithState(ProjectScopeField, { value: '', id: 'scope-test', unassigned: true });

  // Pending state: zero <label> elements, styled .field-label present
  expect(target.querySelectorAll('label')).toHaveLength(0);
  expect(target.querySelector('.form-field > span.field-label')?.textContent).toBe('Project');

  // Error state: still zero <label> elements, styled .field-label present
  await eventually(() => {
    expect(resolveFetch).toBeTypeOf('function');
  });
  resolveFetch(json({ title: 'Unavailable', status: 500 }, 500));
  await eventually(() => {
    assert.isDefined(findButton(target, 'Retry'));
  });
  expect(target.querySelectorAll('label')).toHaveLength(0);
  expect(target.querySelector('.form-field > span.field-label')?.textContent).toBe('Project');

  // Loaded state: <label for="scope-test"> bound to <select id="scope-test">
  shouldFail = false;
  clickButton(target, 'Retry');
  const select = await eventually(() => {
    const found = target.querySelector<HTMLSelectElement>('select#scope-test');
    expect(found).not.toBeNull();
    return found!;
  });
  const label = target.querySelector<HTMLLabelElement>('label[for="scope-test"]');
  expect(label?.textContent).toBe('Project');
  expect(label?.getAttribute('for')).toBe(select.id);
});
