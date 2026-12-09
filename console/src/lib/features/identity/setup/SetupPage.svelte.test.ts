import { expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import SetupPage from './SetupPage.svelte';
import { invalidRequest } from '../test/fixtures';

it('holds the owner form until the server can read a setup token', async () => {
  const configured = vi.fn(() => true).mockReturnValueOnce(false);
  serve(
    routes({
      'GET /api/v1/setup/status': () => ({ setup_required: true, bootstrap_token_configured: configured() }),
      'GET /api/v1/branding': { name: 'OpenLLMProxy', logo: '', accent: '#2563eb' }
    })
  );
  const { target } = mountWithState(SetupPage, { onDone: vi.fn() });

  await eventually(() =>
    expect(target.querySelector('[role="alert"] h1')?.textContent).toBe('No setup token on the server')
  );
  expect(target.querySelector('input[name="setup_token"]')).toBeNull();

  target.querySelector<HTMLButtonElement>('[role="alert"] button')?.click();
  await eventually(() => expect(target.querySelector('input[name="setup_token"]')).not.toBeNull());
});

it('moves to the refused owner field and keeps what no field holds', async () => {
  serve(
    routes({
      'POST /api/v1/setup': invalidRequest(
        { setup_token: 'That token expired.', region: 'Unknown region.' },
        'The owner account was refused.'
      ),
      'GET /api/v1/setup/status': { setup_required: true, bootstrap_token_configured: true },
      'GET /api/v1/branding': { name: 'OpenLLMProxy', logo: '', accent: '#2563eb' }
    })
  );
  const { target } = mountWithState(SetupPage, { onDone: vi.fn() }, { attach: true });
  const input = (label: string) => findControl(target, label);
  await eventually(() => expect(input('Setup token')).not.toBeNull());

  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(input('Display name')));

  setFieldValue(input('Display name'), 'Olive Owner');
  setFieldValue(input('Work email'), 'owner@example.test');
  setFieldValue(input('Password'), 'correct horse battery staple');
  setFieldValue(input('Confirm password'), 'correct horse battery staple');
  setFieldValue(input('Setup token'), 'made-up-token');
  submitForm(target);

  await eventually(() => expect(document.activeElement).toBe(input('Setup token')));
  expect(reportedError(input('Display name'))).toBeUndefined();
  expect(input('Setup token').getAttribute('aria-invalid')).toBe('true');
  expect(target.querySelector('#setupToken-error')?.textContent?.trim()).toBe('That token expired.');
  expect(target.querySelector('form [role="alert"]')?.textContent).toContain('The owner account was refused.');
});
