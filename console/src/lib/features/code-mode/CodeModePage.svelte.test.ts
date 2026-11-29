import { flushSync } from 'svelte';
import { assert, expect, it, vi } from 'vitest';
import { projectKeys } from '#lib/domain/projects/projectKeys.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  mountWithState,
  setFieldValue
} from '#test/mount.js';
import CodeModePage from './CodeModePage.svelte';

it('keeps an unsaved account when a later membership refresh fails', async () => {
  let reachable = true;
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (pathname === '/api/v1/project-memberships')
        return reachable
          ? json({ items: [{ id: 'atlas', name: 'Atlas', role: 'manager' }] })
          : json({ title: 'Service Unavailable', status: 503 }, 503);
      if (pathname === '/api/v1/code/accounts') return json({ items: [] });
      return json({ title: 'Not Found', status: 404 }, 404);
    },
    ['read', 'configure']
  );
  const { target, client } = mountWithState(
    CodeModePage,
    {},
    {
      attach: true,
      configureClient: (client) =>
        client.setDefaultOptions({ queries: { retry: false } })
    }
  );
  await eventually(() =>
    assert.isDefined(findButton(target, 'Create account'))
  );
  clickButton(target, 'Create account');
  const nameField = () => target.querySelector('#code-name');
  await eventually(() => assert.instanceOf(nameField(), HTMLInputElement));
  const name = nameField() as HTMLInputElement;
  setFieldValue(name, 'Team subscription');

  reachable = false;
  await client.refetchQueries({ queryKey: projectKeys.memberships });
  await new Promise((resolve) => setTimeout(resolve));
  flushSync();

  expect(client.getQueryState(projectKeys.memberships)?.status).toBe('error');
  expect(name.isConnected).toBe(true);
  expect(name.value).toBe('Team subscription');
});

it('keeps the current section selected when discarding a draft is refused', async () => {
  const confirm = vi.fn(() => false);
  vi.stubGlobal('confirm', confirm);
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (pathname === '/api/v1/project-memberships')
        return json({
          items: [{ id: 'atlas', name: 'Atlas', role: 'manager' }]
        });
      if (pathname === '/api/v1/code/accounts') return json({ items: [] });
      return json({ title: 'Not Found', status: 404 }, 404);
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(CodeModePage, {}, { attach: true });
  await eventually(() =>
    assert.isDefined(findButton(target, 'Create account'))
  );
  clickButton(target, 'Create account');
  const name = await eventually(() => {
    const field = target.querySelector('#code-name');
    assert.instanceOf(field, HTMLInputElement);
    return field as HTMLInputElement;
  });
  setFieldValue(name, 'Team subscription');
  const section = (value: string) =>
    target.querySelector<HTMLInputElement>(
      `input[name="code-section"][value="${value}"]`
    );

  section('pools')?.click();
  flushSync();

  expect(confirm).toHaveBeenCalledOnce();
  expect(section('accounts')?.checked).toBe(true);
  expect(section('pools')?.checked).toBe(false);
  expect(name.value).toBe('Team subscription');
});

it('keeps an unsaved pool when refreshing its account choices fails', async () => {
  let accountReadFails = false;
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (pathname === '/api/v1/project-memberships')
        return json({
          items: [{ id: 'atlas', name: 'Atlas', role: 'manager' }]
        });
      if (pathname === '/api/v1/code/accounts' && accountReadFails)
        return json({ title: 'Accounts unavailable', status: 503 }, 503);
      return json({ items: [] });
    },
    ['read', 'configure']
  );
  const { target, client } = mountWithState(
    CodeModePage,
    {},
    {
      attach: true,
      configureClient: (client) =>
        client.setDefaultOptions({ queries: { retry: false } })
    }
  );
  const pools = await eventually(() => {
    const control = target.querySelector(
      'input[name="code-section"][value="pools"]'
    );
    assert.instanceOf(control, HTMLInputElement);
    return control as HTMLInputElement;
  });
  pools.click();
  flushSync();
  await eventually(() => assert.isDefined(findButton(target, 'Create pool')));
  clickButton(target, 'Create pool');
  const name = await eventually(() => {
    const field = target.querySelector('#code-name');
    assert.instanceOf(field, HTMLInputElement);
    return field as HTMLInputElement;
  });
  setFieldValue(name, 'On-call pool');
  accountReadFails = true;
  await client.refetchQueries();
  await eventually(() =>
    expect(findButton(target, 'Retry choices')).toBeDefined()
  );
  expect(target.querySelector<HTMLInputElement>('#code-name')?.value).toBe(
    'On-call pool'
  );

  accountReadFails = false;
  clickButton(target, 'Retry choices');
  await eventually(() =>
    expect(findButton(target, 'Retry choices')).toBeUndefined()
  );
  expect(target.querySelector<HTMLInputElement>('#code-name')?.value).toBe(
    'On-call pool'
  );
});

it('requests route editor choices while providers are still loading', async () => {
  const providers = Promise.withResolvers<Response>();
  const requested: string[] = [];
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      requested.push(pathname);
      if (pathname === '/api/v1/project-memberships')
        return json({
          items: [{ id: 'atlas', name: 'Atlas', role: 'manager' }]
        });
      if (pathname === '/api/v1/providers') return providers.promise;
      return json({ items: [] });
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(CodeModePage, {}, { attach: true });
  const routes = await eventually(() => {
    const control = target.querySelector(
      'input[name="code-section"][value="routes"]'
    );
    assert.instanceOf(control, HTMLInputElement);
    return control as HTMLInputElement;
  });
  routes.click();
  flushSync();
  await eventually(() => assert.isDefined(findButton(target, 'Create route')));
  clickButton(target, 'Create route');
  await eventually(() => expect(requested).toContain('/api/v1/code/pools'));
  providers.resolve(json({ items: [] }));
});
