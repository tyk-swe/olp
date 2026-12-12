import { expect, it, vi } from 'vitest';
import { toasts } from '#lib/components/toasts.svelte.js';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton as button, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ExportSinksPanel from './ExportSinksPanel.svelte';
import { exportSink, focusDataset } from './test/fixtures';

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

it('finishes a sink save that is still running when its editor closes', async () => {
  const listed = vi.fn(() => ({ items: [sink] }));
  const update = Promise.withResolvers<Response>();
  serve(
    routes({ 'GET /api/v1/observability/sinks': listed, 'PATCH /api/v1/observability/sinks/*': () => update.promise }),
    ['read', 'settings']
  );
  const target = renderPanel();

  await eventually(() => clickButton(target, 'Edit'));
  clickButton(document, 'Save sink');
  await eventually(() => expect(button(document, 'Saving…')).toBeDefined());
  document.querySelector('dialog')?.close();
  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(button(target, 'Delete')?.disabled).toBe(true);
  const reads = listed.mock.calls.length;
  update.resolve(json(sink));

  await eventually(() => expect(toasts.items.map(({ message }) => message)).toEqual(['Sink updated']));
  expect(listed.mock.calls.length).toBeGreaterThan(reads);
  expect(button(target, 'Delete')?.disabled).toBe(false);
});

it.each([
  { fields: 'no', errors: undefined },
  { fields: 'only', errors: { destination: [{ code: 'invalid', message: 'Destination must use https.' }] } }
])('reports a sink save refusal with $fields field errors that lands after its editor closes', async ({ errors }) => {
  const update = Promise.withResolvers<Response>();
  serve(
    routes({
      'GET /api/v1/observability/sinks': { items: [sink] },
      'PATCH /api/v1/observability/sinks/*': () => update.promise
    }),
    ['read', 'settings']
  );
  const target = renderPanel();

  await eventually(() => clickButton(target, 'Edit'));
  clickButton(document, 'Save sink');
  await eventually(() => expect(button(document, 'Saving…')).toBeDefined());
  const dialog = document.querySelector('dialog')!;
  const exit = Promise.withResolvers<void>();
  dialog.getAnimations = () => [{ finished: exit.promise } as never];
  document.querySelector<HTMLButtonElement>('dialog [aria-label="Close"]')?.click();
  update.resolve(json({ title: 'The collector rejected the destination.', status: 422, errors }, 422));
  await eventually(() => expect(button(target, 'Delete')?.disabled).toBe(false));
  exit.resolve();

  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(target.textContent).toContain('The collector rejected the destination.');
});

it('closes the sink editor and confirms the save before the list refresh fails', async () => {
  const listed = vi.fn<() => object>(() => ({ items: [sink] }));
  serve(routes({ 'GET /api/v1/observability/sinks': () => listed(), 'PATCH /api/v1/observability/sinks/*': sink }), [
    'read',
    'settings'
  ]);
  const target = renderPanel();

  await eventually(() => clickButton(target, 'Edit'));
  listed.mockReturnValue(problem(503, 'Sinks are unavailable.'));
  clickButton(document, 'Save sink');

  await eventually(() => expect(target.textContent).toContain('Saved, but the list could not be refreshed.'));
  expect(document.querySelector('dialog')).toBeNull();
  expect(toasts.items.map(({ message }) => message)).toEqual(['Sink updated']);
});

it('refreshes a delivery lookup on repeat and after looking up another attempt', async () => {
  const attempt = '00000000-0000-4000-8000-000000000020';
  const other = '00000000-0000-4000-8000-000000000021';
  const lookupPath = `/api/v1/observability/sinks/${sink.export_sink_id}/metering-deliveries`;
  const outcome = vi
    .fn<() => string>()
    .mockReturnValueOnce('pending')
    .mockReturnValueOnce('retrying')
    .mockReturnValue('accepted');
  serve(
    routes({
      'GET /api/v1/observability/sinks': { items: [exportSink({ streams: ['metering'], format: 'cloudevents' })] },
      [`GET ${lookupPath}/${attempt}`]: () => ({
        export_sink_id: sink.export_sink_id,
        attempt_id: attempt,
        outcome: outcome()
      }),
      [`GET ${lookupPath}/${other}`]: {
        export_sink_id: sink.export_sink_id,
        attempt_id: other,
        outcome: 'no_retained_evidence'
      }
    }),
    ['read', 'settings']
  );
  const target = renderPanel();

  await eventually(() => expect(button(target, 'Delivery lookup')).toBeDefined());
  clickButton(target, 'Delivery lookup');
  const input = findControl(target, 'Attempt ID');
  const lookUp = async (id: string, status: string) => {
    setFieldValue(input, id);
    clickButton(target, 'Look up');
    await eventually(() => expect(target.querySelector('.delivery-lookup')?.textContent).toContain(status));
  };

  await lookUp(attempt, 'Pending');
  await lookUp(attempt, 'Retrying');
  await lookUp(other, 'No retained evidence');
  await lookUp(attempt, 'Accepted by sink');
  expect(outcome).toHaveBeenCalledTimes(3);
});

it('keeps datasets on screen without paging on from them while older ones load', async () => {
  const older = Promise.withResolvers<Response>();
  const dataset = (charge_date: string) => focusDataset({ charge_date, row_count: 1, billed_cost: '0', current: true });
  serve(
    routes({
      'GET /api/v1/observability/sinks': {
        items: [exportSink({ type: 's3', streams: ['focus'], format: 'csv_gzip' })]
      },
      'GET /api/v1/observability/sinks/*/focus-datasets': (request) =>
        new URL(request.url).searchParams.get('cursor')
          ? older.promise
          : json({ items: [dataset('2026-02-02')], next_cursor: 'older' })
    }),
    ['read', 'settings']
  );
  const target = renderPanel();
  await eventually(() => expect(button(target, 'Datasets')).toBeDefined());
  clickButton(target, 'Datasets');
  await eventually(() => expect(button(target, 'Older datasets')?.disabled).toBe(false));

  clickButton(target, 'Older datasets');
  expect(target.textContent).toContain('2026-02-02');
  expect(button(target, 'Older datasets')?.disabled).toBe(true);

  older.resolve(json({ items: [dataset('2026-01-01')] }));
  await eventually(() => expect(target.textContent).toContain('2026-01-01'));
  expect(target.textContent).not.toContain('2026-02-02');
});
