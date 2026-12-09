import { createRawSnippet, flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';

vi.mock('$app/state', () => ({ page: { url: new URL('http://console.test/keys') } }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}), afterNavigate: vi.fn(), beforeNavigate: vi.fn() }));

const { default: ConsoleLayout } = await import('./+layout.svelte');

const user = {
  id: 'owner',
  email: 'owner@example.test',
  display_name: 'Owner',
  role: 'owner',
  access_scope: 'global'
} as const;
const children = createRawSnippet(() => ({ render: () => '<input aria-label="Draft" />' }));

it('discards page state when the signed-in principal changes', async () => {
  serve((request) =>
    new URL(request.url).pathname === '/api/v1/sessions/current'
      ? json({ csrf_token: 'fixture-csrf', operations: [], user })
      : json({ items: [] })
  );
  const { target } = mountWithState(ConsoleLayout, { children });
  const draft = await eventually(() => {
    const input = target.querySelector<HTMLInputElement>('input[aria-label="Draft"]');
    expect(input).not.toBeNull();
    return input!;
  });
  draft.value = 'unsaved';

  authLifecycle.establishSession({ user: { ...user, role: 'viewer', operations: [] }, csrf_token: 'fixture-csrf' });
  flushSync();

  const next = target.querySelector<HTMLInputElement>('input[aria-label="Draft"]');
  expect(next).not.toBeNull();
  expect(next).not.toBe(draft);
  expect(next?.value).toBe('');
});
