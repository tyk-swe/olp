import { expect, it, onTestFinished, vi } from 'vitest';
import { toasts } from '#lib/components/toasts.svelte.js';
import { managerMembership, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState, setFieldValue } from '#test/mount.js';
import type { MCPServer } from '#lib/features/agents/servers/serverApi.js';
import { mcpServer } from '#lib/features/agents/test/fixtures.js';
import GrantsPage from './GrantsPage.svelte';

vi.mock('$app/navigation', () => ({ beforeNavigate: vi.fn(), goto: vi.fn() }));

const configuredServer: MCPServer = mcpServer({
  oauth: {
    client_id: 'client',
    audience: 'audience',
    scopes: ['read'],
    authorization_endpoint: 'https://auth.example.test/authorize',
    token_endpoint: 'https://auth.example.test/token'
  }
});

it('reports saved authorization settings and a claimed enrollment', async () => {
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers/server': configuredServer,
      'PUT /api/v1/mcp-servers/server': configuredServer,
      'GET /api/v1/mcp-servers': { items: [configuredServer] },
      'POST /api/v1/mcp-grant-enrollments/claim': { enrollment: { id: 'grant' }, state: 'pending' }
    }),
    ['read', 'configure', 'keys', 'self']
  );
  const originalURL = window.location.href;
  window.history.replaceState(null, '', window.location.pathname);
  onTestFinished(() => window.history.replaceState(null, '', originalURL));
  const { target } = mountWithState(GrantsPage, undefined, { attach: true });
  const button = (label: string) => findButton(target, label);
  await eventually(() => expect(target.querySelector('select option[value="server"]')).not.toBeNull());
  const selection = target.querySelector('select option[value="server"]')?.closest<HTMLSelectElement>('select');
  expect(selection).not.toBeNull();
  if (!selection) return;
  setFieldValue(selection, configuredServer.id, 'change');
  await eventually(() => expect(button('Save authorization settings')).toBeDefined());
  const authorizationForm = button('Save authorization settings')?.closest('form');
  if (!authorizationForm) throw new Error('Missing authorization form');
  authorizationForm.requestSubmit();
  const reported = () => toasts.items.map((toast) => toast.message);
  await eventually(() => expect(reported()).toContain('Personal authorization configuration saved'));
  window.history.replaceState(null, '', '#grant.token');
  window.dispatchEvent(new HashChangeEvent('hashchange'));
  await eventually(() => expect(button('Claim enrollment')).toBeDefined());
  button('Claim enrollment')?.click();
  await eventually(() => expect(reported()).toContain('Enrollment claimed. Authorization is pending'));
});

it.each([
  {
    button: 'Authorize in browser',
    link: 'Sign in upstream',
    invalidURL: '/authorize',
    validURL: 'https://identity.example.test/authorize?state=example',
    authorization: (authorization_url: string) => ({ authorization_url })
  },
  {
    button: 'Use device authorization',
    link: 'the authorization page',
    invalidURL: 'ftp://identity.example.test/device',
    validURL: 'http://localhost:8081/device',
    authorization: (verification_url: string) => ({ device: { verification_url, user_code: 'EXAMPLE', interval: 5 } })
  }
])(
  'only shows an HTTP(S) link after choosing $button',
  async ({ button, link, invalidURL, validURL, authorization }) => {
    const attempts = vi.fn<() => string>().mockReturnValueOnce(invalidURL).mockReturnValue(validURL);
    serve(
      routes({
        'POST /api/v1/mcp-grant-enrollments/claim': { enrollment: { id: 'grant' }, state: 'pending' },
        'POST /api/v1/mcp-grant-enrollments/grant/authorize': () => ({ state: 'pending', ...authorization(attempts()) })
      }),
      ['read', 'configure', 'keys', 'self']
    );
    const originalURL = window.location.href;
    window.history.replaceState(null, '', '#grant.token');
    onTestFinished(() => window.history.replaceState(null, '', originalURL));
    const { target } = mountWithState(GrantsPage);
    const authorizationLink = () =>
      [...target.querySelectorAll('a')].find((anchor) => anchor.textContent?.trim() === link);

    await eventually(() => expect(findButton(target, 'Claim enrollment')).toBeDefined());
    findButton(target, 'Claim enrollment')?.click();
    await eventually(() => expect(findButton(target, button)).toBeDefined());
    findButton(target, button)?.click();
    await eventually(() =>
      expect(target.querySelector('[role="alert"]')?.textContent?.trim()).toBe(
        'The personal grant authorization response is invalid'
      )
    );
    expect(authorizationLink()).toBeUndefined();

    findButton(target, button)?.click();
    await eventually(() => expect(authorizationLink()?.getAttribute('href')).toBe(validURL));
  }
);
