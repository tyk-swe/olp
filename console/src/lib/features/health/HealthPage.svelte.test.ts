import { expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import HealthPage from './HealthPage.svelte';

function readFacts(target: ParentNode) {
  return (label: string) =>
    [...target.querySelectorAll('dt')]
      .find((term) => term.textContent?.trim() === label)
      ?.nextElementSibling?.textContent?.trim() ?? '';
}

it.each([
  { stale: null, reported: 'Unknown', checkpoints: 'Unknown', progress: 'Unknown' },
  { stale: 0, reported: '0', checkpoints: 'Unknown', progress: 'No progress recorded' },
  { stale: 1, reported: '1', checkpoints: 'Behind', progress: 'No progress recorded' }
])('reports missing diagnostics with $stale stale tasks', async (scenario) => {
  const { stale, reported, checkpoints, progress } = scenario;
  serve(
    routes({
      '/api/v1/health/ready': {
        status: 'degraded',
        asynchronous_plane: 'unknown',
        asynchronous_plane_current: false,
        asynchronous_plane_drained: false,
        worker_tasks_stale: stale,
        worker_tasks_unknown: stale == null ? null : 0,
        media_reconciliation_pending: 0,
        request_metadata_gateway_unresolved_epochs: null,
        request_metadata_consumer_pending_events: null
      }
    }),
    ['read']
  );
  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  const value = readFacts(target);

  await eventually(() => expect(value('Stale task checkpoints')).toBe(reported));
  expect(value('Checkpoints')).toBe(checkpoints);
  expect(value('Last progress')).toBe(progress);
  expect(value('Queues')).toBe('Unknown');
  expect(value('Worker checkpoint')).toBe('Unknown');
  expect(value('Unreviewed gateway restarts')).toBe('Unknown');
  expect(value('Pending acknowledgements')).toBe('Unknown');
  expect(value('Pending')).toBe('0');
});
