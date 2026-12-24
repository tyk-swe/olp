import { expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import InvitationsPanel from './InvitationsPanel.svelte';
import { invalidRequest } from '../test/fixtures';

const capabilities = { local_login_enabled: true, payload_capture_active: false, oidc_login_enabled: false };

it('reports a refused invitation at the input that holds it', async () => {
  const invited = vi.fn();
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      'GET /api/v1/invitations': { items: [], next_cursor: null },
      'POST /api/v1/invitations': async (request) => {
        invited(await request.json());
        return invalidRequest({ email: 'Use a work address.' });
      }
    }),
    ['access', 'access_read']
  );
  const { target } = mountWithState(InvitationsPanel, {}, { attach: true });
  const email = await eventually(() => {
    const input = findControl(target, 'Email address');
    expect(input.disabled).toBe(false);
    return input;
  });

  setFieldValue(email, 'olive');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(email));
  expect(reportedError(email)).toBe('Enter a valid email address.');
  expect(invited).not.toHaveBeenCalled();

  setFieldValue(email, ' owner@example.test ');
  submitForm(target);
  await eventually(() => expect(reportedError(email)).toBe('Use a work address.'));
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
  expect(invited).toHaveBeenCalledExactlyOnceWith({
    email: 'owner@example.test',
    role: 'developer',
    expires_in_hours: 168
  });
});
