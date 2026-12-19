import { describe, expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { mountState } from '#test/mount.js';
import type { GrantEnrollment } from './grants.js';
import { GrantEnrollmentState } from './grantEnrollment.svelte.js';
import { grantEnrollment, provider as providerFixture } from '#lib/features/providers/test/fixtures.js';

const provider = providerFixture({ id: 'provider-id', etag: 'provider-version' });
const enrollment = grantEnrollment({ provider_id: provider.id, input: 'secret' });
const deviceEnrollment: GrantEnrollment = {
  id: enrollment.id,
  provider_id: enrollment.provider_id,
  slot_id: enrollment.slot_id,
  expires_at: enrollment.expires_at,
  device: { interval: 5, user_code: 'device-code', verification_url: 'https://example.test/device' }
};
const basePath = `/api/v1/providers/${provider.id}/grant-enrollments`;
const enrollmentPath = `${basePath}/${enrollment.id}`;

function grant() {
  const error = vi.fn();
  const completed = vi.fn();
  const { value: state } = mountState(() => new GrantEnrollmentState({ allowed: () => true, error, completed }));
  return { state, error, completed };
}

function serveEnrollment(started: GrantEnrollment, endpoints: Parameters<typeof routes>[0] = {}) {
  serve(routes({ [`POST ${basePath}`]: started, ...endpoints }), ['read', 'configure']);
}

describe('provider grant enrollment', () => {
  it.each([
    ['denied', 'was denied upstream'],
    ['expired', 'expired before it was approved']
  ])('ends a device grant that is %s', async (status, reason) => {
    serveEnrollment(deviceEnrollment, { [`POST ${enrollmentPath}/poll`]: { status } });
    const { state, error, completed } = grant();
    await state.start(provider);

    await expect(state.poll()).resolves.toBeNull();
    expect(state.enrollment).toBeNull();
    expect(error).toHaveBeenLastCalledWith(`The device sign-in ${reason}. Start enrollment again.`);
    expect(completed).not.toHaveBeenCalled();
  });

  it('clears a pasted secret when an enrollment is canceled', async () => {
    const cancel = vi.fn();
    serveEnrollment(enrollment, { [`DELETE ${enrollmentPath}`]: cancel });
    const { state } = grant();
    await state.start(provider);
    state.input = 'upstream-secret';

    await state.cancel();

    expect(cancel).toHaveBeenCalledOnce();
    expect(state.input).toBe('');
    expect(state.enrollment).toBeNull();
    expect(state.busy).toBe('');
  });
});
