import { expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState } from '#test/mount.js';
import HealthPage from './HealthPage.svelte';

it('keeps previous gateway epochs read only while the next page loads', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/health/ready')
        return json({ status: 'ready', generation: 1 });
      if (url.pathname !== '/api/v1/request-metadata/gateway-epochs')
        return new Promise<Response>(() => {});
      return url.searchParams.has('cursor')
        ? new Promise<Response>(() => {})
        : json({
            items: [
              {
                process_epoch: 'epoch',
                gateway_instance: 'gateway-1',
                started_at: '2026-01-01T00:00:00Z',
                updated_at: '2026-01-01T00:00:00Z',
                accepted: 1,
                persisted: 0,
                dropped: 0,
                abandoned: 0,
                uncertain_event_lower_bound: 1,
                retrying: false,
                writer_closed: true
              }
            ],
            next_cursor: 'older'
          });
    },
    ['read', 'settings', 'usage']
  );
  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() =>
    expect(findButton(target, 'Acknowledge epoch')?.disabled).toBe(false)
  );

  const pages = target.querySelector(
    'nav[aria-label="Unresolved gateway epoch pages"]'
  )!;
  [...pages.querySelectorAll('button')]
    .find((button) => button.textContent?.trim() === 'Next')!
    .click();

  await eventually(() =>
    expect(findButton(target, 'Acknowledge epoch')?.disabled).toBe(true)
  );
});
