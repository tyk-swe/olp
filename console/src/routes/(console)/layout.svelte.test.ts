import { createRawSnippet, flushSync } from 'svelte';
import { beforeEach, expect, it, vi } from 'vitest';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, problem, serve } from '#lib/session/test/transport.js';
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

beforeEach(() => {
  document.title = '';
});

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

it('sets descriptive page titles across checking and unavailable session-gate phases', async () => {
  let resolveSession!: (response: Response) => void;
  const sessionRequest = new Promise<Response>((resolve) => {
    resolveSession = resolve;
  });

  vi.stubGlobal('fetch', (input: RequestInfo | URL) => {
    const path = new URL(input instanceof Request ? input.url : String(input), window.location.origin).pathname;
    if (path === '/api/v1/sessions/current') return sessionRequest;
    return Promise.resolve(problem(503, 'Service unavailable'));
  });

  mountWithState(ConsoleLayout, { children });
  expect(document.title).toBe('Verifying session · OpenLLMProxy');

  resolveSession(problem(503, 'Session service unreachable'));

  await eventually(() => {
    expect(document.title).toBe('Session unavailable · OpenLLMProxy');
  });
});

it('does not override a child route title once authenticated', async () => {
  serve((request) =>
    new URL(request.url).pathname === '/api/v1/sessions/current'
      ? json({ csrf_token: 'fixture-csrf', operations: [], user })
      : json({ items: [] })
  );
  const titledChildren = createRawSnippet(() => ({
    render: () => '<div data-route="keys"></div>',
    setup: () => {
      document.title = 'API keys · OpenLLMProxy';
    }
  }));

  const { target } = mountWithState(ConsoleLayout, { children: titledChildren });
  await eventually(() => {
    expect(target.querySelector('[data-route="keys"]')).not.toBeNull();
  });

  expect(document.title).toBe('API keys · OpenLLMProxy');
});
