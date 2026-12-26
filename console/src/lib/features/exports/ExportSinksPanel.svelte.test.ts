import { expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton as button,
  findControl,
  mountWithState,
  setFieldValue,
  submitForm
} from '#test/mount.js';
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

it('creates a sink using a vendor preset with structured credentials instead of raw JSON', async () => {
  const created = vi.fn<(body: unknown) => void>();
  serve(
    routes({
      'GET /api/v1/observability/sinks': { items: [] },
      'GET /api/v1/projects': { items: [] },
      'GET /api/v1/routes': { items: [] },
      'POST /api/v1/observability/sinks': async (request) => {
        const body: unknown = await request.json();
        created(body);
        return json(exportSink({ name: 'Langfuse US', type: 'otlp_logs', format: 'otlp' }), 201);
      }
    }),
    ['read', 'settings']
  );
  const target = renderPanel();

  await eventually(() => expect(button(target, 'New sink')).toBeDefined());
  clickButton(target, 'New sink');
  await eventually(() => expect(findControl(target, 'Vendor preset', HTMLSelectElement)).toBeDefined());

  setFieldValue(findControl(target, 'Name'), 'Langfuse US');
  setFieldValue(findControl(target, 'Vendor preset', HTMLSelectElement), 'langfuse');
  await eventually(() => expect(findControl(target, 'Region', HTMLSelectElement)).toBeDefined());
  setFieldValue(findControl(target, 'Region', HTMLSelectElement), 'us');

  expect(findControl(target, 'Destination').value).toBe('https://us.cloud.langfuse.com/api/public/otel/v1/logs');
  expect(target.textContent).not.toContain('Credential JSON');

  setFieldValue(findControl(target, 'Public key'), 'pk-lf-test');
  setFieldValue(findControl(target, 'Secret key'), 'sk-lf-test');
  submitForm(target);

  await eventually(() => expect(created).toHaveBeenCalledOnce());
  expect(created.mock.calls[0][0]).toMatchObject({
    name: 'Langfuse US',
    type: 'otlp_logs',
    format: 'otlp',
    destination: 'https://us.cloud.langfuse.com/api/public/otel/v1/logs',
    streams: ['requests', 'attempts', 'trace_spans'],
    credential: { headers: { Authorization: `Basic ${btoa('pk-lf-test:sk-lf-test')}` } }
  });
});

it('sends a synchronous test from the sink row and edit dialog and renders outcome details', async () => {
  const tested = vi
    .fn<() => Response>()
    .mockReturnValueOnce(json({ status: 'delivered', duration_ms: 42 }))
    .mockReturnValueOnce(json({ status: 'failed', duration_ms: 118, error_code: 'otlp_rejected' }));
  serve(
    routes({
      'GET /api/v1/observability/sinks': { items: [sink] },
      'GET /api/v1/projects': { items: [] },
      'GET /api/v1/routes': { items: [] },
      'POST /api/v1/observability/sinks/*/test': () => tested()
    }),
    ['read', 'settings']
  );
  const target = renderPanel();

  await eventually(() => expect(button(target, 'Send test')).toBeDefined());
  clickButton(target, 'Send test');
  await eventually(() => expect(target.textContent).toContain('Delivered'));
  expect(target.textContent).toContain('42 ms');

  clickButton(target, 'Close');
  await eventually(() => expect(button(target, 'Edit')).toBeDefined());
  clickButton(target, 'Edit');
  await eventually(() => expect(button(target, 'Test saved sink')).toBeDefined());
  clickButton(target, 'Test saved sink');

  await eventually(() => expect(target.textContent).toContain('otlp_rejected'));
  expect(target.textContent).toContain('118 ms');
  expect(target.textContent).toContain('OTLP collector rejected');
  expect(tested).toHaveBeenCalledTimes(2);
});

it('gives repeated per-row sink action buttons unique accessible names starting with their visible labels', async () => {
  const cloudEventsSink = exportSink({
    export_sink_id: 'sink-ce',
    name: 'production-events',
    format: 'cloudevents',
    enabled: true
  });
  const csvSink = exportSink({
    export_sink_id: 'sink-csv',
    name: 'billing-archive',
    format: 'csv_gzip',
    enabled: false
  });
  serve(routes({ 'GET /api/v1/observability/sinks': { items: [cloudEventsSink, csvSink] } }), ['read', 'settings']);
  const target = renderPanel();

  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(2));

  const rowButtons = [...target.querySelectorAll('tbody button')];
  expect(rowButtons.map(accessibleName)).toEqual([
    'Gaps for production-events',
    'Delivery lookup for production-events',
    'Send test to production-events',
    'Edit production-events',
    'Disable production-events',
    'Delete production-events',
    'Gaps for billing-archive',
    'Datasets for billing-archive',
    'Send test to billing-archive',
    'Edit billing-archive',
    'Enable billing-archive',
    'Delete billing-archive'
  ]);
  for (const el of rowButtons) {
    expect(accessibleName(el).startsWith(visibleLabel(el))).toBe(true);
  }
  expect(labelContentNameMismatches(target)).toEqual([]);
});
