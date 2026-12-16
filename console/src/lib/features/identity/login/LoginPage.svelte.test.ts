import { expect, it, vi } from 'vitest';
import { sessionKeys } from '#lib/session/api.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import LoginPage from './LoginPage.svelte';

vi.mock('$app/state', () => ({ page: { url: new URL('http://localhost/login') } }));

it('uses sign-in options from the redirect without requesting them again', async () => {
  const read = vi.fn(() => ({ local_login_enabled: false, oidc_login_enabled: true }));
  serve(routes({ '/api/v1/auth/capabilities': read }));
  const { target } = mountWithState(
    LoginPage,
    {},
    {
      configureClient(client) {
        client.setQueryData(sessionKeys.serviceCapabilities, { local_login_enabled: true, oidc_login_enabled: false });
      }
    }
  );
  await eventually(() => findControl(target, 'Email'));
  expect(read).not.toHaveBeenCalled();
});

it('reports a missing credential at the input that holds it', async () => {
  const logins = vi.fn();
  serve((request) => {
    if (new URL(request.url).pathname !== '/api/v1/auth/capabilities') logins(request.method);
    return json({ local_login_enabled: true, payload_capture_active: false, oidc_login_enabled: false });
  });
  const { target } = mountWithState(LoginPage, {}, { attach: true });
  const email = await eventually(() => findControl(target, 'Email'));
  const password = findControl(target, 'Password');

  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(email));
  expect(reportedError(email)).toBe('Enter your email.');
  expect(reportedError(password)).toBe('Enter your password.');

  setFieldValue(email, 'owner@example.test');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(password));
  expect(reportedError(email)).toBeUndefined();
  expect(reportedError(password)).toBe('Enter your password.');
  expect(target.querySelector('[role="alert"]')).toBeNull();
  expect(logins).not.toHaveBeenCalledWith('POST');
});

it('shows progress only on the SAML option while SAML sign-in starts', async () => {
  const started = Promise.withResolvers<Response>();
  serve((request) =>
    new URL(request.url).pathname === '/api/v1/auth/capabilities'
      ? json({
          local_login_enabled: false,
          payload_capture_active: false,
          oidc_login_enabled: true,
          saml_login_enabled: true
        })
      : started.promise
  );
  const { target } = mountWithState(LoginPage, {}, { attach: true });
  const saml = await eventually(() => {
    const button = findButton(target, 'Continue with SAML');
    expect(button).toBeDefined();
    return button;
  });

  saml?.click();

  await eventually(() => expect(saml?.getAttribute('aria-busy')).toBe('true'));
  expect(target.textContent).toContain('Continue with single sign-on');
  expect(target.textContent).not.toContain('Starting single sign-on');
});
