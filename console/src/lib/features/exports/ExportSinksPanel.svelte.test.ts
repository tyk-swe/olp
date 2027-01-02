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
import type { ExportSink } from './api';
import ExportSinksPanel from './ExportSinksPanel.svelte';
import { exportSink, focusDataset } from './test/fixtures';
import type { ProjectMembership } from '#lib/domain/projects/api.js';

const sink = exportSink();

function renderPanel(memberships: ProjectMembership[] = []) {
  return mountWithState(
    ExportSinksPanel,
    { canManageInstallation: true, canManageProjects: true, canMutate: () => true, memberships },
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
        return json(exportSink({ name: 'Langfuse US', type: 'otlp_traces', format: 'otlp' }), 201);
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

  expect(findControl(target, 'Destination').value).toBe('https://us.cloud.langfuse.com/api/public/otel/v1/traces');
  expect(target.textContent).not.toContain('Credential JSON');

  setFieldValue(findControl(target, 'Public key'), 'pk-lf-test');
  setFieldValue(findControl(target, 'Secret key'), 'sk-lf-test');
  submitForm(target);

  await eventually(() => expect(created).toHaveBeenCalledOnce());
  expect(created.mock.calls[0][0]).toMatchObject({
    name: 'Langfuse US',
    type: 'otlp_traces',
    format: 'otlp',
    destination: 'https://us.cloud.langfuse.com/api/public/otel/v1/traces',
    streams: ['requests', 'attempts', 'trace_spans'],
    credential: { headers: { Authorization: `Basic ${btoa('pk-lf-test:sk-lf-test')}` } }
  });
});

it('sends a synchronous test from the sink row modal and inline inside the edit drawer with plain-language outcomes', async () => {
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
  expect(target.querySelectorAll('dialog')).toHaveLength(1);
  expect(target.textContent).toContain('42 ms');

  clickButton(target, 'Close');
  await eventually(() => expect(button(target, 'Edit')).toBeDefined());
  clickButton(target, 'Edit');
  await eventually(() => expect(button(target, 'Test saved sink')).toBeDefined());
  clickButton(target, 'Test saved sink');

  await eventually(() => expect(target.textContent).toContain('OTLP collector rejected the test event'));
  expect(target.querySelectorAll('dialog')).toHaveLength(1);
  expect(target.textContent).toContain('118 ms');
  expect(target.textContent).not.toContain('otlp_rejected');
  expect(tested).toHaveBeenCalledTimes(2);
});

it('shows preset lock hints on Type and Format and accurate Custom preset copy', async () => {
  serve(
    routes({
      'GET /api/v1/observability/sinks': { items: [] },
      'GET /api/v1/projects': { items: [] },
      'GET /api/v1/routes': { items: [] }
    }),
    ['read', 'settings']
  );
  const target = renderPanel();

  await eventually(() => expect(button(target, 'New sink')).toBeDefined());
  clickButton(target, 'New sink');
  await eventually(() => expect(findControl(target, 'Vendor preset', HTMLSelectElement)).toBeDefined());

  expect(target.textContent).toContain('structured credential fields');
  expect(target.textContent).not.toContain('raw credential JSON');

  setFieldValue(findControl(target, 'Vendor preset', HTMLSelectElement), 'langfuse');
  await eventually(() =>
    expect(target.textContent).toContain('Locked by the Langfuse preset. Switch Vendor preset to Custom to unlock.')
  );
  expect(findControl(target, 'Type', HTMLSelectElement).disabled).toBe(true);
  expect(findControl(target, 'Format', HTMLSelectElement).disabled).toBe(true);

  setFieldValue(findControl(target, 'Vendor preset', HTMLSelectElement), 'custom');
  await eventually(() => expect(findControl(target, 'Type', HTMLSelectElement).disabled).toBe(false));
  expect(findControl(target, 'Format', HTMLSelectElement).disabled).toBe(false);
});

it('disables custom KeyValueField inputs and buttons when Clear stored credential is checked', async () => {
  serve(
    routes({
      'GET /api/v1/observability/sinks': { items: [sink] },
      'GET /api/v1/projects': { items: [] },
      'GET /api/v1/routes': { items: [] }
    }),
    ['read', 'settings']
  );
  const target = renderPanel();

  await eventually(() => expect(button(target, 'Edit')).toBeDefined());
  clickButton(target, 'Edit');
  await eventually(() => expect(button(target, 'Add field')).toBeDefined());

  clickButton(target, 'Add field');
  await eventually(() => expect(target.querySelector('.kv-row input')).not.toBeNull());

  const clearCheckbox = findControl(target, 'Clear stored credential', HTMLInputElement);
  const kvFieldset = target.querySelector<HTMLFieldSetElement>('fieldset.kv-card')!;
  const jsonTextarea = target.querySelector<HTMLTextAreaElement>('textarea')!;
  expect(kvFieldset.disabled).toBe(false);
  expect(jsonTextarea.disabled).toBe(false);

  clearCheckbox.click();
  await eventually(() => expect(kvFieldset.disabled).toBe(true));
  expect(jsonTextarea.disabled).toBe(true);
  expect(target.textContent).toContain('Stored credentials will be removed when you save this sink.');

  clearCheckbox.click();
  await eventually(() => expect(kvFieldset.disabled).toBe(false));
  expect(jsonTextarea.disabled).toBe(false);
});

it('preserves a custom destination URL when changing Region in edit mode while still updating known preset endpoints', async () => {
  const customLangfuseSink = exportSink({
    export_sink_id: 'sink-custom-langfuse',
    name: 'Internal Langfuse',
    type: 'otlp_logs',
    format: 'otlp',
    destination: 'https://langfuse.internal.example/api/public/otel/v1/logs'
  });
  const cloudLangfuseSink = exportSink({
    export_sink_id: 'sink-cloud-langfuse',
    name: 'Cloud Langfuse',
    type: 'otlp_logs',
    format: 'otlp',
    destination: 'https://cloud.langfuse.com/api/public/otel/v1/logs'
  });
  serve(
    routes({
      'GET /api/v1/observability/sinks': { items: [customLangfuseSink, cloudLangfuseSink] },
      'GET /api/v1/projects': { items: [] },
      'GET /api/v1/routes': { items: [] }
    }),
    ['read', 'settings']
  );
  const target = renderPanel();

  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(2));
  const [editCustom, editCloud] = [...target.querySelectorAll<HTMLButtonElement>('tbody button')].filter(
    (el) => visibleLabel(el) === 'Edit'
  );

  editCustom.click();
  await eventually(() => expect(findControl(target, 'Region', HTMLSelectElement)).toBeDefined());
  setFieldValue(findControl(target, 'Region', HTMLSelectElement), 'us');
  expect(findControl(target, 'Destination').value).toBe('https://langfuse.internal.example/api/public/otel/v1/logs');

  clickButton(target, 'Cancel');
  await eventually(() => expect(button(document, 'Discard changes')).toBeDefined());
  clickButton(document, 'Discard changes');
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());

  editCloud.click();
  await eventually(() => expect(findControl(target, 'Region', HTMLSelectElement)).toBeDefined());
  setFieldValue(findControl(target, 'Region', HTMLSelectElement), 'us');
  expect(findControl(target, 'Destination').value).toBe('https://us.cloud.langfuse.com/api/public/otel/v1/logs');
});

async function saveEditedSink(current: ExportSink, edit: (target: HTMLElement) => void) {
  const saved = vi.fn<(body: unknown) => void>();
  serve(
    routes({
      'GET /api/v1/observability/sinks': { items: [current] },
      'PATCH /api/v1/observability/sinks/*': async (request) => {
        saved(await request.json());
        return current;
      }
    }),
    ['read', 'settings']
  );
  const target = renderPanel();

  await eventually(() => expect(button(target, 'Edit')).toBeDefined());
  clickButton(target, 'Edit');
  await eventually(() => expect(button(target, 'Save sink')).toBeDefined());
  edit(target);
  clickButton(target, 'Save sink');
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  return saved.mock.calls[0][0];
}

it('rotates one part of a webhook credential without replacing the rest', async () => {
  const body = await saveEditedSink(exportSink({ credential_configured: true }), (target) => {
    setFieldValue(findControl(target, 'Vendor preset', HTMLSelectElement), 'https_webhook');
    setFieldValue(findControl(target, 'Signing secret'), 'rotated-secret-00002');
  });

  expect(body).toMatchObject({ credential_patch: { signing_secret: 'rotated-secret-00002' } });
  expect(body).not.toHaveProperty('credential');
});

it('resets the CloudEvents source when the field is emptied', async () => {
  const current = exportSink({ format: 'cloudevents', streams: ['metering'], settings: { source: '/my/source' } });
  const body = await saveEditedSink(current, (target) => {
    setFieldValue(findControl(target, 'CloudEvents source'), '');
  });

  // Omitting `settings` would keep the stored source.
  expect(body).toHaveProperty('settings', null);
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

it('renders resolved project links, fallback IDs, deduplicated OTLP labels, human-readable error codes, and StatusBadge', async () => {
  const knownProjectId = '11111111-1111-4111-8111-111111111111';
  const unknownProjectId = '22222222-2222-4222-8222-222222222222';
  const otlpLogsSink = exportSink({
    export_sink_id: 'sink-otlp-logs',
    name: 'Logs OTLP',
    project_id: knownProjectId,
    type: 'otlp_logs',
    format: 'otlp',
    enabled: true,
    status: [{ stream: 'audit', pending: 3, pending_error_codes: ['otlp_rejected', 'timeout'] }]
  });
  const otlpTracesSink = exportSink({
    export_sink_id: 'sink-otlp-traces',
    name: 'Traces OTLP',
    project_id: unknownProjectId,
    type: 'otlp_traces',
    format: 'otlp',
    enabled: false,
    status: []
  });
  const globalCsvSink = exportSink({
    export_sink_id: 'sink-focus',
    name: 'FOCUS Billing',
    project_id: null,
    type: 'azure_blob',
    format: 'csv_gzip',
    enabled: true,
    status: []
  });
  const cloudEventsSink = exportSink({
    export_sink_id: 'sink-metering',
    name: 'Metering Webhook',
    project_id: null,
    type: 'https',
    format: 'cloudevents',
    enabled: true,
    status: []
  });

  serve(
    routes({
      'GET /api/v1/observability/sinks': { items: [otlpLogsSink, otlpTracesSink, globalCsvSink, cloudEventsSink] },
      'GET /api/v1/observability/sinks/sink-focus/focus-datasets': {
        items: [focusDataset({ charge_date: '2026-02-01', last_error_code: 'generation' })]
      },
      'GET /api/v1/observability/sinks/sink-metering/metering-deliveries/attempt-123': {
        attempt_id: 'attempt-123',
        outcome: 'retrying',
        last_error_code: 'evidence_unavailable',
        attempts: 2
      }
    }),
    ['read', 'settings']
  );

  const target = renderPanel([{ id: knownProjectId, name: 'Atlas', role: 'manager' }]);
  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(4));

  const [logsRow, tracesRow, focusRow] = [...target.querySelectorAll('tbody tr')];

  // Type column: OTLP labels are deduplicated, distinct pairs remain joined.
  expect(logsRow.querySelectorAll('td')[1].textContent?.trim()).toBe('OTLP logs');
  expect(tracesRow.querySelectorAll('td')[1].textContent?.trim()).toBe('OTLP traces');
  expect(focusRow.querySelectorAll('td')[1].textContent?.trim()).toBe('Azure Blob · FOCUS 1.4 (gzip CSV)');

  // Project column: resolved EntityLink, EntityName fallback ID, and Installation-wide.
  const projectLink = logsRow.querySelector<HTMLAnchorElement>(`a[href$="/projects/${knownProjectId}"]`);
  expect(projectLink?.textContent?.trim()).toBe('Atlas');
  expect(tracesRow.querySelectorAll('td')[2].textContent?.trim()).toBe(unknownProjectId);
  expect(focusRow.querySelectorAll('td')[2].textContent?.trim()).toBe('Installation-wide');

  // Delivery column: pending_error_codes mapped to human-readable labels.
  const deliveryCell = logsRow.querySelectorAll('td')[4].textContent ?? '';
  expect(deliveryCell).toContain('Errors: OTLP payload rejected, Destination timed out');
  expect(deliveryCell).not.toContain('otlp_rejected');

  // State column: StatusBadge for Enabled and Disabled.
  const enabledBadge = logsRow.querySelectorAll('td')[5].querySelector('.badge');
  expect(enabledBadge?.textContent?.trim()).toBe('Enabled');
  expect(enabledBadge?.classList.contains('success')).toBe(true);
  const disabledBadge = tracesRow.querySelectorAll('td')[5].querySelector('.badge');
  expect(disabledBadge?.textContent?.trim()).toBe('Disabled');
  expect(disabledBadge?.classList.contains('success')).toBe(false);

  // Expanded FOCUS datasets panel formats last_error_code.
  clickButton(target, 'Datasets');
  await eventually(() => {
    const statusCell = target.querySelector('.gap-row tbody td:last-child');
    expect(statusCell?.textContent?.trim()).toBe('Dataset generation failed');
  });

  // Expanded Metering delivery lookup panel formats last_error_code.
  clickButton(target, 'Delivery lookup');
  await eventually(() => expect(findControl(target, 'Attempt ID')).toBeDefined());
  setFieldValue(findControl(target, 'Attempt ID'), 'attempt-123');
  submitForm(target);
  await eventually(() => expect(target.textContent).toContain('Evidence unavailable'));
  expect(target.textContent).not.toContain('evidence_unavailable');
});
