import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountWithState, setFieldValue } from '#test/mount.js';
import ExposurePage from './ExposurePage.svelte';
import ToolCallsPage from './ToolCallsPage.svelte';

it.each([
  {
    name: 'tool calls',
    path: '/api/v1/mcp-tool-calls',
    mount: () => mountWithState(ToolCallsPage, {}, { attach: true })
  },
  {
    name: 'provisional exposure',
    path: '/api/v1/execution-debits',
    mount: () => mountWithState(ExposurePage, {}, { attach: true })
  }
])('filters $name by an API key UUID', async ({ path, mount }) => {
  const requestedKey = vi.fn();
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname === path) requestedKey(url.searchParams.get('api_key_id'));
    return json({ items: [] });
  });
  const { target } = mount();
  const input = target.querySelector('input');
  const key = crypto.randomUUID();

  setFieldValue(input!, key);
  clickButton(target, 'Filter');

  await eventually(() => expect(requestedKey).toHaveBeenLastCalledWith(key));
});

it('populates project filter from project memberships without calling owner-only projects endpoint', async () => {
  const requests = vi.fn<(path: string) => void>();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      requests(path);
      if (path === '/api/v1/projects')
        return json({ title: 'Forbidden', status: 403 }, 403);
      if (path === '/api/v1/project-memberships')
        return json({
          items: [{ id: 'proj-1', name: 'Alpha project', role: 'member' }]
        });
      return json({ items: [] });
    },
    ['read']
  );
  const { target } = mountWithState(ToolCallsPage, {}, { attach: true });

  await eventually(() =>
    expect(target.querySelector('option[value="proj-1"]')?.textContent).toBe(
      'Alpha project'
    )
  );
  expect(requests).not.toHaveBeenCalledWith('/api/v1/projects');
});
