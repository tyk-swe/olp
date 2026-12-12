import { expect, it, vi } from 'vitest';
import { formatDate } from '#lib/format.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState } from '#test/mount.js';
import type { ProviderHealth } from './api.js';
import HealthPage from './HealthPage.svelte';

function readFacts(target: ParentNode) {
  return (label: string) =>
    [...target.querySelectorAll('dt')]
      .find((term) => term.textContent?.trim() === label)
      ?.nextElementSibling?.textContent?.trim() ?? '';
}

it('shows a failed active health check separately from an earlier successful connection test', async () => {
  const provider = {
    provider_id: 'provider',
    provider_name: 'Demo',
    provider_kind: 'plugin',
    provider_state: 'active',
    status: 'healthy',
    attempt_count: 0,
    success_count: 0,
    rate_limit_count: 0,
    server_error_count: 0,
    transport_error_count: 0,
    circuit_open_until: null,
    last_probe_status: 'succeeded',
    last_probe_detail: 'Discovered 2 models.',
    last_probe_at: '2026-01-02T10:00:00Z',
    active_probe: {
      status: 'unhealthy',
      class: 'timeout',
      model: 'example-chat',
      observed_at: '2026-01-02T10:08:00Z',
      latency_ms: 5000
    }
  } satisfies ProviderHealth;
  serve(
    routes({
      '/api/v1/health/ready': { status: 'ready', generation: 1 },
      '/api/v1/provider-health': { window_minutes: 15, items: [provider], shared_state: 'current' }
    }),
    ['read']
  );
  const { target } = mountWithState(HealthPage);
  await eventually(() => expect(target.textContent).toContain(provider.provider_name));
  const value = readFacts(target);
  const active = value('Active health check');
  expect(active).toContain('Unhealthy');
  expect(active).toContain(provider.active_probe.model);
  expect(active).toContain(formatDate(provider.active_probe.observed_at));
  const connection = value('Last connection test');
  expect(connection).toContain('Succeeded');
  expect(connection).toContain(provider.last_probe_detail);
  expect(connection).toContain(formatDate(provider.last_probe_at));
});

it('keeps previous gateway epochs read only while the next page loads', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/health/ready') return json({ status: 'ready', generation: 1 });
      if (url.pathname !== '/api/v1/request-metadata/gateway-epochs') return new Promise<Response>(() => {});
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
  await eventually(() => expect(findButton(target, 'Acknowledge epoch')?.disabled).toBe(false));

  const pages = target.querySelector('nav[aria-label="Unresolved gateway epoch pages"]')!;
  [...pages.querySelectorAll('button')].find((button) => button.textContent?.trim() === 'Next')!.click();

  await eventually(() => expect(findButton(target, 'Acknowledge epoch')?.disabled).toBe(true));
});

it('skips usage completeness polling when the user lacks usage permission', async () => {
  const requested = vi.fn<(path: string) => void>();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      requested(path);
      if (path === '/api/v1/health/ready') return json({ status: 'ready', generation: 1 });
      if (path === '/api/v1/provider-health') return json({ window_minutes: 15, items: [] });
      if (path === '/api/v1/runtime-generations') return json({ items: [] });
      return json({ title: 'Forbidden', status: 403 }, 403);
    },
    ['read']
  );
  const { target } = mountWithState(HealthPage, undefined, { attach: true });

  await eventually(() => expect(target.textContent).toContain('Background workers'));
  expect(requested).not.toHaveBeenCalledWith('/api/v1/usage/completeness');
  expect(target.textContent).not.toContain('Usage accounting');
});

it.each([
  { stale: null, reported: 'Unknown', checkpoints: 'Unknown', progress: 'Unknown' },
  { stale: 0, reported: '0', checkpoints: 'Unknown', progress: 'No progress recorded' },
  { stale: 1, reported: '1', checkpoints: 'Behind', progress: 'No progress recorded' }
])('reports missing diagnostics with $stale stale tasks', async (scenario) => {
  const { stale, reported, checkpoints, progress } = scenario;
  serve(
    (request) => {
      if (new URL(request.url).pathname === '/api/v1/health/ready') {
        return json({
          status: 'degraded',
          asynchronous_plane: 'unknown',
          asynchronous_plane_current: false,
          asynchronous_plane_drained: false,
          worker_tasks_stale: stale,
          worker_tasks_unknown: stale == null ? null : 0,
          media_reconciliation_pending: 0,
          request_metadata_gateway_unresolved_epochs: null,
          request_metadata_consumer_pending_events: null
        });
      }
      return json({ items: [] });
    },
    ['read']
  );
  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  const value = readFacts(target);

  await eventually(() => expect(value('Stale task checkpoints')).toBe(reported));
  expect(value('Checkpoints')).toBe(checkpoints);
  expect(value('Last progress')).toBe(progress);
  expect(value('Queues')).toBe('Unknown');
  expect(value('Worker checkpoint')).toBe('Unknown');
  expect(value('Unresolved gateway epochs')).toBe('Unknown');
  expect(value('Pending acknowledgements')).toBe('Unknown');
  expect(value('Pending')).toBe('0');
});
