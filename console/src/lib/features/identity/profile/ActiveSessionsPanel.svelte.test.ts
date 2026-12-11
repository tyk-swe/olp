import { describe, expect, it, vi } from 'vitest';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import SessionsPanel from '../sessions/SessionsPanel.svelte';
import ActiveSessionsPanel from './ActiveSessionsPanel.svelte';

const other = {
  id: 'other',
  current: false,
  user_id: 'owner',
  created_at: '2026-01-01T00:00:00Z',
  last_seen_at: '2026-01-01T00:00:00Z',
  expires_at: '2999-01-01T00:00:00Z'
};
const current = { ...other, id: 'this-browser', current: true };

it('keeps previous sessions read only while the next page loads', async () => {
  serve(
    (request) =>
      new URL(request.url).searchParams.has('cursor')
        ? new Promise<Response>(() => {})
        : json({ items: [other], next_cursor: 'older' }),
    ['read']
  );
  const { target } = mountWithState(ActiveSessionsPanel, undefined, { attach: true });
  await eventually(() => expect(findButton(target, 'Revoke')?.disabled).toBe(false));

  clickButton(target, 'Next');

  await eventually(() => expect(findButton(target, 'Revoke')?.disabled).toBe(true));
});

describe.each([
  { name: 'profile', panel: ActiveSessionsPanel },
  { name: 'sessions', panel: SessionsPanel }
])('$name panel', ({ panel }) => {
  function renderSessions() {
    const deleted = vi.fn<(id: string) => void>();
    serve(
      routes({
        'GET /api/v1/sessions': () => ({
          items: [other, current].filter((session) => !deleted.mock.calls.some(([id]) => id === session.id))
        }),
        'DELETE /api/v1/sessions/*': (_request, [id]) => deleted(id)
      }),
      ['read', 'manage_sessions']
    );
    const { target } = mountWithState(panel, undefined, { attach: true });
    return { deleted, target };
  }

  async function choose(target: HTMLElement, action: string, choice: string) {
    await eventually(() => expect(findButton(target, action)?.disabled).toBe(false));
    clickButton(target, action);
    const dialog = document.querySelector('dialog')!;
    clickButton(dialog, choice);
    await eventually(() => expect(dialog.isConnected).toBe(false));
  }

  it('refreshes the list and stays signed in after confirming another session’s revocation', async () => {
    const { target, deleted } = renderSessions();
    await choose(target, 'Revoke', 'Cancel');
    expect(deleted).not.toHaveBeenCalled();
    await choose(target, 'Revoke', 'Sign out');

    await eventually(() => expect(findButton(target, 'Revoke')).toBeUndefined());
    expect(deleted).toHaveBeenCalledExactlyOnceWith(other.id);
    expect(findButton(target, 'Sign out')).toBeDefined();
    expect(authLifecycle.snapshot().phase).toBe('authenticated');
  });

  it('ends the current session through the logout endpoint after confirmation', async () => {
    const { target, deleted } = renderSessions();
    await choose(target, 'Sign out', 'Cancel');
    expect(deleted).not.toHaveBeenCalled();
    expect(authLifecycle.snapshot().phase).toBe('authenticated');

    await choose(target, 'Sign out', 'Sign out');
    await eventually(() => expect(authLifecycle.snapshot().phase).toBe('anonymous'));
    expect(deleted).toHaveBeenCalledExactlyOnceWith('current');
  });
});
