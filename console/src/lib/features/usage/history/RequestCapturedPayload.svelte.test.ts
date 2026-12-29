import { expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountWithState } from '#test/mount.js';
import type { RequestDetail } from './api.js';
import RequestCapturedPayload from './RequestCapturedPayload.svelte';

it('makes unstructured input keyboard-scrollable with its own name', async () => {
  serve(
    routes({
      'GET /api/v1/requests/req-1/payload': {
        input: { custom: 'redacted' },
        byte_size: 64,
        captured_at: '2026-12-24T00:00:00Z',
        expires_at: '2026-12-25T00:00:00Z'
      }
    }),
    ['usage', 'read', 'read_payloads']
  );
  const { target } = mountWithState(RequestCapturedPayload, {
    data: { id: 'req-1', local_payload_available: true } as RequestDetail
  });
  clickButton(target, 'Load captured payload');
  await eventually(() => {
    const input = target.querySelector<HTMLElement>('[role="region"][aria-label="Captured input"]');
    expect(input?.tabIndex).toBe(0);
    expect(input?.textContent).toContain('redacted');
    expect(input?.style.maxHeight).toBe('24rem');
  });
});
