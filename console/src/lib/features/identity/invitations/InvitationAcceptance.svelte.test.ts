import { expect, it, onTestFinished, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState } from '#test/mount.js';
import InvitationAcceptance from './InvitationAcceptance.svelte';

vi.mock('$app/navigation', () => ({ goto: vi.fn() }));

it('drops the availability failure once a retry succeeds', async () => {
  const originalURL = window.location.href;
  window.history.replaceState(null, '', '#token=invitation-token');
  onTestFinished(() => window.history.replaceState(null, '', originalURL));
  const checks = vi
    .fn<() => Response>()
    .mockReturnValueOnce(
      json(
        { title: 'Unavailable', status: 503, detail: 'The service is busy.' },
        503
      )
    )
    .mockReturnValue(
      json({
        local_login_enabled: true,
        notifications_active: false,
        payload_capture_active: false,
        oidc_login_enabled: false
      })
    );
  serve((request) =>
    new URL(request.url).pathname === '/api/v1/auth/capabilities'
      ? checks()
      : json({})
  );
  const { target } = mountWithState(InvitationAcceptance, {}, { attach: true });
  const retry = await eventually(() => {
    expect(target.textContent).toContain('The service is busy.');
    const button = findButton(target, 'Retry');
    expect(button).toBeDefined();
    return button;
  });

  retry?.click();

  await eventually(() =>
    expect(findButton(target, 'Accept invitation')).toBeDefined()
  );
  expect(target.textContent).not.toContain('The service is busy.');
});
