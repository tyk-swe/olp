import { describe, expect, it, vi } from 'vitest';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { eventually } from '#test/eventually.js';
import { mountState } from '#test/mount.js';
import type { GrantEnrollment } from './grants.js';
import { GrantEnrollmentState } from './grantEnrollment.svelte.js';
import {
  grantCompletion,
  grantEnrollment,
  provider as providerFixture
} from '#lib/features/providers/test/fixtures.js';

const provider = providerFixture({ id: 'provider-id', etag: 'provider-version' });
const enrollment = grantEnrollment({ provider_id: provider.id, input: 'secret' });
const deviceEnrollment: GrantEnrollment = {
  id: enrollment.id,
  provider_id: enrollment.provider_id,
  slot_id: enrollment.slot_id,
  expires_at: enrollment.expires_at,
  device: { interval: 5, user_code: 'device-code', verification_url: 'https://example.test/device' }
};
const completion = grantCompletion({ provider_id: provider.id });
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
  it('starts once for the selected slot using the displayed provider revision', async () => {
    const start = vi.fn(async (request: Request) => {
      expect(request.headers.get('If-Match')).toBe(`"${provider.etag}"`);
      expect(await request.json()).toEqual({ slot_id: enrollment.slot_id });
      return enrollment;
    });
    serveEnrollment(enrollment, { [`POST ${basePath}`]: start, [`DELETE ${enrollmentPath}`]: () => undefined });
    const { state } = grant();

    await state.start(provider, enrollment.slot_id);
    await state.start(provider, enrollment.slot_id);

    expect(state.enrollment).toEqual(enrollment);
    expect(state.busy).toBe('');
    expect(start).toHaveBeenCalledOnce();
    await state.cancel();
  });

  it('requires input and clears the pasted secret before sending it once', async () => {
    const continueEnrollment = vi.fn(async (request: Request) => {
      expect(state.input).toBe('');
      expect(await request.json()).toEqual({ input: 'upstream-secret' });
      return completion;
    });
    serveEnrollment(enrollment, { [`POST ${enrollmentPath}/continue`]: continueEnrollment });
    const { state, error, completed } = grant();
    await state.start(provider);

    state.input = '   ';
    await state.continue();
    expect(error).toHaveBeenLastCalledWith('Paste the callback URL, code or key the upstream issued.');
    expect(continueEnrollment).not.toHaveBeenCalled();

    state.input = ' upstream-secret ';
    await state.continue();
    await state.continue();
    expect(continueEnrollment).toHaveBeenCalledOnce();
    expect(state.input).toBe('');
    expect(state.enrollment).toBeNull();
    expect(completed).toHaveBeenCalledOnce();
    expect(completed).toHaveBeenCalledWith(completion, expect.objectContaining({ secret: true }));
  });

  it('keeps polling a pending device grant and completes it when approved', async () => {
    const poll = vi
      .fn()
      .mockReturnValueOnce({ status: 'pending', interval: 9 })
      .mockReturnValueOnce({ status: 'completed', completion });
    serveEnrollment(deviceEnrollment, { [`POST ${enrollmentPath}/poll`]: poll });
    const { state, completed } = grant();
    await state.start(provider);

    await expect(state.poll()).resolves.toBe(9);
    expect(state.enrollment).toEqual(deviceEnrollment);
    await expect(state.poll()).resolves.toBeNull();
    expect(state.enrollment).toBeNull();
    expect(completed).toHaveBeenCalledWith(completion, expect.objectContaining({ secret: false }));
  });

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

  it('keeps a device grant on a transient error and ends it on refusal', async () => {
    const poll = vi
      .fn()
      .mockReturnValueOnce(problem(503, 'Try again'))
      .mockReturnValueOnce(problem(403, 'Access denied'));
    serveEnrollment(deviceEnrollment, { [`POST ${enrollmentPath}/poll`]: poll });
    const { state, error } = grant();
    await state.start(provider);

    await expect(state.poll()).resolves.toBe(5);
    expect(state.enrollment).toEqual(deviceEnrollment);
    expect(error).not.toHaveBeenCalledWith('Try again');
    await expect(state.poll()).resolves.toBeNull();
    expect(state.enrollment).toBeNull();
    expect(error).toHaveBeenLastCalledWith('Access denied');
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

  it('discards and cancels an enrollment that arrives after a principal change', async () => {
    const release = Promise.withResolvers<void>();
    const start = vi.fn(async () => {
      await release.promise;
      return enrollment;
    });
    const cancel = vi.fn();
    serveEnrollment(enrollment, { [`POST ${basePath}`]: start, [`DELETE ${enrollmentPath}`]: cancel });
    const { state, completed } = grant();
    const pending = state.start(provider);
    await eventually(() => expect(start).toHaveBeenCalledOnce());

    authLifecycle.establishSession({
      user: {
        id: 'another-owner',
        email: 'another@example.test',
        display_name: 'Another owner',
        role: 'owner',
        access_scope: 'global',
        operations: ['read', 'configure']
      },
      csrf_token: 'fixture-csrf'
    });
    release.resolve();
    await pending;

    await eventually(() => expect(cancel).toHaveBeenCalledOnce());
    expect(state.enrollment).toBeNull();
    expect(state.busy).toBe('');
    expect(completed).not.toHaveBeenCalled();
  });
});
