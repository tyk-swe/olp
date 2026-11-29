import { expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import ActiveSessionsPanel from './ActiveSessionsPanel.svelte';

it('keeps previous sessions read only while the next page loads', async () => {
  serve(
    (request) =>
      new URL(request.url).searchParams.has('cursor')
        ? new Promise<Response>(() => {})
        : json({
            items: [
              {
                id: 'other',
                current: false,
                created_at: '2026-01-01T00:00:00Z',
                last_seen_at: '2026-01-01T00:00:00Z',
                expires_at: '2999-01-01T00:00:00Z'
              }
            ],
            next_cursor: 'older'
          }),
    ['read']
  );
  const { target } = mountWithState(ActiveSessionsPanel, undefined, {
    attach: true
  });
  await eventually(() =>
    expect(findButton(target, 'Revoke')?.disabled).toBe(false)
  );

  clickButton(target, 'Next');

  await eventually(() =>
    expect(findButton(target, 'Revoke')?.disabled).toBe(true)
  );
});
