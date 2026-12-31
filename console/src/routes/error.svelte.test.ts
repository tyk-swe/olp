import { beforeEach, expect, it, vi } from 'vitest';
import { json, problem } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState } from '#test/mount.js';

const pageState = vi.hoisted(() => ({ status: 500, error: null as { message: string } | null }));

vi.mock('$app/state', () => ({ page: pageState }));
vi.mock('$app/paths', () => ({ resolve: (path: string) => `/${path}` }));
vi.mock('#lib/shell/BrandLink.svelte', () => ({ default: () => {} }));
vi.mock('#lib/shell/branding/BrandingHead.svelte', () => ({ default: () => {} }));
vi.mock('#lib/shell/theme/ThemeToggle.svelte', () => ({ default: () => {} }));

const { default: ErrorPage } = await import('./+error.svelte');

function renderError(status: number, message?: string) {
  pageState.status = status;
  pageState.error = message !== undefined ? { message } : null;
  return mountWithState(ErrorPage);
}

beforeEach(() => {
  document.title = '';
  vi.stubGlobal('fetch', () => Promise.resolve(problem(503, 'Unavailable')));
  pageState.status = 500;
  pageState.error = null;
});

it('renders sign-in guidance for 401 errors', () => {
  const { target } = renderError(401, 'Session token expired');
  expect(target.querySelector('h1')?.textContent).toContain('session has expired');
  expect(target.textContent).toContain('Error 401');
  expect(target.querySelector('[role="alert"]')?.textContent).toBe('Session token expired');
  const signIn = target.querySelector<HTMLAnchorElement>('a[href="/login"]');
  expect(signIn?.textContent?.trim()).toBe('Sign in');
});

it('renders access-denied guidance for 403 errors', () => {
  const { target } = renderError(403, 'Insufficient permissions');
  expect(target.querySelector('h1')?.textContent).toContain('do not have access');
  expect(target.textContent).toContain('Error 403');
  expect(target.querySelector('[role="alert"]')?.textContent).toBe('Insufficient permissions');
  expect(target.querySelector('a[href="/"]')?.textContent?.trim()).toBe('Return to overview');
});

it('renders not-found guidance for 404 errors', () => {
  const { target } = renderError(404, 'No matching route');
  expect(target.querySelector('h1')?.textContent).toContain('Page not found');
  expect(target.textContent).toContain('Error 404');
  expect(document.title).toBe('Error 404 · OpenLLMProxy');
  expect(target.querySelector('[role="alert"]')?.textContent).toBe('No matching route');
  expect(findButton(target, 'Go back')).not.toBeNull();
});

it('renders server error guidance for 5xx errors and strips multiline stack traces', () => {
  const { target } = renderError(503, 'Upstream unavailable\n    at fetchData (app.js:42:10)');
  expect(target.querySelector('h1')?.textContent).toContain('server error');
  expect(target.textContent).toContain('Error 503');
  expect(target.querySelector('[role="alert"]')?.textContent).toBe('Upstream unavailable');
  expect(target.textContent).not.toContain('at fetchData');
  expect(findButton(target, 'Reload page')).not.toBeNull();
});

it('renders network error guidance when status is 0', () => {
  const { target } = renderError(0, 'Failed to fetch');
  expect(target.querySelector('h1')?.textContent).toContain('Unable to connect');
  expect(target.textContent).toContain('Network error');
  expect(document.title).toBe('Network error · OpenLLMProxy');
  expect(target.querySelector('[role="alert"]')?.textContent).toBe('Failed to fetch');
  expect(findButton(target, 'Reload page')).not.toBeNull();
});

it('omits the detail alert when page.error.message is empty', () => {
  const { target } = renderError(500, '   ');
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it('includes the configured brand name in the error page title when branding resolves', async () => {
  vi.stubGlobal('fetch', () => Promise.resolve(json({ name: 'Acme Gateway' })));

  mountWithState(ErrorPage);

  await eventually(() => {
    expect(document.title).toBe('Error 500 · Acme Gateway');
  });
});

it('renders inside the SetupFrame landmark with a skip link', () => {
  const { target } = renderError(404);
  const skipLink = target.querySelector<HTMLAnchorElement>('a.skip-link');
  const main = target.querySelector('main#setup-content');
  expect(skipLink?.getAttribute('href')).toBe('#setup-content');
  expect(main).not.toBeNull();
  expect(main?.getAttribute('tabindex')).toBe('-1');
  expect(main?.querySelector('h1')?.textContent).toContain('Page not found');
});
