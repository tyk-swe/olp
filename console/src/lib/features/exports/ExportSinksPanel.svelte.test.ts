import { expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton as button, mountWithState } from '#test/mount.js';
import ExportSinksPanel from './ExportSinksPanel.svelte';
import { exportSink } from './test/fixtures';

const sink = exportSink();

function renderPanel() {
  return mountWithState(
    ExportSinksPanel,
    { canManageInstallation: true, canManageProjects: true, canMutate: () => true, memberships: [] },
    {
      attach: true,
      configureClient: (client) => client.setDefaultOptions({ queries: { retry: false, staleTime: 30_000 } })
    }
  ).target;
}

it('deletes a sink only after the deletion is confirmed', async () => {
  const deleted = vi.fn();
  const deletion = Promise.withResolvers<Response>();
  serve(
    routes({
      'GET /api/v1/observability/sinks': { items: [sink] },
      'DELETE /api/v1/observability/sinks/*': (request) => {
        deleted(new URL(request.url).pathname);
        return deletion.promise;
      }
    }),
    ['read', 'settings']
  );
  const target = renderPanel();

  await eventually(() => expect(button(target, 'Delete')).toBeDefined());
  clickButton(target, 'Delete');
  await eventually(() => expect(button(document, 'Cancel')).toBeDefined());
  clickButton(document, 'Cancel');
  await Promise.resolve();
  expect(deleted).not.toHaveBeenCalled();

  clickButton(target, 'Delete');
  await eventually(() => expect(button(document, 'Delete sink')).toBeDefined());
  clickButton(document, 'Delete sink');
  await eventually(() =>
    expect(deleted).toHaveBeenCalledExactlyOnceWith(`/api/v1/observability/sinks/${sink.export_sink_id}`)
  );
  expect(button(target, 'Disable')?.disabled).toBe(true);
  expect(button(target, 'Delete')?.disabled).toBe(true);
  deletion.resolve(new Response(null, { status: 204 }));
  await eventually(() => expect(button(target, 'Disable')?.disabled).toBe(false));
});
