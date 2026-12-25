import { afterEach, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import type { beforeNavigate } from '$app/navigation';
import { unsavedChangesPrompt } from '#lib/editing/unsavedChangesPrompt.svelte.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';

type BeforeNavigate = Parameters<Parameters<typeof beforeNavigate>[0]>[0];
const navGuards = vi.hoisted(() => [] as ((event: BeforeNavigate) => void)[]);
const gotoMock = vi.hoisted(() => vi.fn<(url: string | URL) => Promise<void>>(() => Promise.resolve()));
const mockUrl = vi.hoisted(() => ({ url: new URL('http://localhost/investigations/new') }));

vi.mock('$app/state', () => ({ page: mockUrl }));
vi.mock('$app/navigation', () => ({
  beforeNavigate: (guard: (event: BeforeNavigate) => void) => navGuards.push(guard),
  goto: gotoMock
}));

const { default: InvestigationNewPage } = await import('./InvestigationNewPage.svelte');

afterEach(() => {
  unsavedChangesPrompt.current?.finish(false);
  navGuards.length = 0;
  gotoMock.mockReset();
  gotoMock.mockResolvedValue(undefined);
  mockUrl.url = new URL('http://localhost/investigations/new');
});

function attemptNavigation(to: string) {
  const cancel = vi.fn();
  const event = {
    type: 'link',
    shallow: false,
    from: { url: new URL('/investigations/new', 'http://console.test') },
    to: { url: new URL(to, 'http://console.test') },
    cancel
  } as unknown as BeforeNavigate;
  navGuards.forEach((guard) => guard(event));
  return cancel;
}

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

it('guards navigation when filters, evidence references, or summary are edited and navigates cleanly after save', async () => {
  mockUrl.url = new URL('http://localhost/investigations/new?project=proj-1&run=run-initial');
  const created = vi.fn();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/project-memberships') {
        return json({ items: [{ id: 'proj-1', name: 'Alpha', role: 'manager' }] });
      }
      if (request.method === 'POST' && path === '/api/v1/investigations') {
        created(await request.json());
        return json({ id: 'inv-123' }, 201);
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );
  gotoMock.mockImplementation(async (url) => {
    const cancel = attemptNavigation(typeof url === 'string' ? url : url.href);
    expect(cancel).not.toHaveBeenCalled();
  });

  const { target } = mountWithState(InvestigationNewPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelector('option[value="proj-1"]')).not.toBeNull());

  // Initial query-param values are clean
  expect(attemptNavigation('/investigations')).not.toHaveBeenCalled();

  // Editing a filter triggers the navigation guard
  const toolInput = findControl(target, 'Tool');
  setFieldValue(toolInput, 'search_docs');
  flushSync();
  expect(attemptNavigation('/investigations')).toHaveBeenCalledOnce();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();

  // Reverting filter clears dirty state
  setFieldValue(toolInput, '');
  flushSync();
  expect(attemptNavigation('/investigations')).not.toHaveBeenCalled();

  // Adding an evidence reference triggers the navigation guard
  setFieldValue(findControl(target, 'Evidence ID'), 'step-42');
  findButton(target, 'Add evidence')!.click();
  flushSync();
  expect(attemptNavigation('/investigations')).toHaveBeenCalledOnce();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();

  // Filling in summary and saving navigates cleanly without triggering discard prompt
  setFieldValue(findControl(target, 'Summary', HTMLTextAreaElement), 'Latency spike during tool execution');
  flushSync();
  findButton(target, 'Save investigation')!.click();

  await eventually(() => expect(created).toHaveBeenCalledOnce());
  await eventually(() => expect(gotoMock).toHaveBeenCalledOnce());
  expect(unsavedChangesPrompt.current).toBeNull();
});
