import { expect, it } from 'vitest';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import ObservabilityPanel from './ObservabilityPanel.svelte';
import { capturePolicy, exportSink } from './test/fixtures';

const projectId = '00000000-0000-4000-8000-000000000020';

it('shows a retryable error when project memberships fail and restores edit controls and project link on retry', async () => {
  let membershipsAvailable = false;
  const projectSink = exportSink({ project_id: projectId, name: 'Project telemetry sink' });

  serve(
    routes({
      'GET /api/v1/project-memberships': () =>
        membershipsAvailable
          ? { items: [{ id: projectId, name: 'Atlas', role: 'manager' }] }
          : json({ title: 'Service Unavailable', status: 503, detail: 'Memberships unavailable.' }, 503),
      'GET /api/v1/observability/sinks': { items: [projectSink] }
    }),
    ['read', 'settings']
  );

  // Project-scoped manager relies on memberships to determine writable projects.
  authLifecycle.establishSession({
    user: {
      id: 'manager-1',
      email: 'manager@example.test',
      display_name: 'Morgan Manager',
      role: 'operator',
      access_scope: 'assigned',
      operations: ['read', 'keys']
    },
    csrf_token: 'fixture-csrf'
  });

  const { target } = mountWithState(ObservabilityPanel, { view: 'telemetry' }, { attach: true });

  await eventually(() => {
    const alert = target.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain('Project edit permissions didn’t load');
    expect(alert?.textContent).toContain('Memberships unavailable.');
  });

  // Sink table loads with project ID fallback (not literal 'Project') while edit controls stay hidden.
  await eventually(() => expect(target.textContent).toContain('Project telemetry sink'));
  const projectCellBefore = target.querySelectorAll('tbody td')[2];
  expect(projectCellBefore?.textContent?.trim()).toBe(projectId);
  expect(projectCellBefore?.textContent?.trim()).not.toBe('Project');
  expect(findButton(target, 'Edit')).toBeUndefined();
  expect(findButton(target, 'Delete')).toBeUndefined();

  membershipsAvailable = true;
  clickButton(target, 'Retry');

  await eventually(() => expect(findButton(target, 'Edit')).toBeDefined());
  expect(findButton(target, 'Delete')).toBeDefined();
  expect(target.querySelector('[role="alert"]')).toBeNull();
  const projectLink = target.querySelector<HTMLAnchorElement>(`tbody a[href$="/projects/${projectId}"]`);
  expect(projectLink?.textContent?.trim()).toBe('Atlas');
});

it('passes memberships to CapturePoliciesPanel and formats scope, sink type, redactor popovers, and state badges', async () => {
  const revisionId = 'rev-uuid-0000-4000-8000-000000000099';
  const projectPolicy = capturePolicy({
    id: 'pol-1',
    project_id: projectId,
    route_slug: 'chat-prod',
    sink: 'sink-otlp',
    redact: ['prod-pii'],
    redactor_revisions: [
      { name: 'prod-pii', guardrail_id: 'det-1', type: 'builtin.pii', revision: 3, revision_id: revisionId }
    ],
    enabled: true
  });
  const globalPolicy = capturePolicy({
    id: 'pol-2',
    project_id: null,
    route_slug: null,
    sink: 'sink-azure',
    redact: [],
    enabled: false
  });

  serve(
    routes({
      'GET /api/v1/project-memberships': { items: [{ id: projectId, name: 'Atlas', role: 'manager' }] },
      'GET /api/v1/observability/capture': { enabled: true, etag: 'cap-etag' },
      'GET /api/v1/observability/capture-policies': { items: [projectPolicy, globalPolicy] },
      'GET /api/v1/observability/capture-sinks': {
        items: [
          { export_sink_id: 'sink-otlp', name: 'Langfuse', type: 'otlp_traces' },
          { export_sink_id: 'sink-azure', name: 'Archive', type: 'azure_blob' }
        ]
      },
      'GET /api/v1/guardrails': { items: [] }
    }),
    ['read', 'settings']
  );

  const { target } = mountWithState(ObservabilityPanel, { view: 'capture' }, { attach: true });

  await eventually(() => expect(target.querySelectorAll('tbody tr')).toHaveLength(2));
  const [projectRow, globalRow] = [...target.querySelectorAll('tbody tr')];

  // Scope column: resolved project link + route link for project row, Installation-wide for global row.
  const projectLink = projectRow.querySelector<HTMLAnchorElement>(`a[href$="/projects/${projectId}"]`);
  expect(projectLink?.textContent?.trim()).toBe('Atlas');
  const routeLink = projectRow.querySelector<HTMLAnchorElement>('a[href$="/routes/chat-prod"]');
  expect(routeLink?.textContent?.trim()).toBe('chat-prod');
  expect(globalRow.querySelectorAll('td')[0].textContent?.trim()).toBe('Installation-wide');

  // Sink column: human-readable labels, no raw enum keys.
  expect(projectRow.querySelectorAll('td')[1].textContent?.trim()).toBe('Langfuse (OTLP traces)');
  expect(globalRow.querySelectorAll('td')[1].textContent?.trim()).toBe('Archive (Azure Blob)');
  expect(target.textContent).not.toContain('otlp_traces');
  expect(target.textContent).not.toContain('azure_blob');

  // Redactors column: detector name + revision number inline, raw UUID hidden until popover opens.
  const redactorCell = projectRow.querySelectorAll('td')[4];
  expect(redactorCell.textContent).toContain('prod-pii · revision 3');
  expect(redactorCell.textContent).not.toContain(revisionId);
  const popoverTrigger = redactorCell.querySelector<HTMLButtonElement>('button.info-popover-trigger')!;
  popoverTrigger.click();
  await eventually(() => expect(redactorCell.textContent).toContain(revisionId));

  // State column: StatusBadge instead of plain Yes/No.
  const enabledBadge = projectRow.querySelectorAll('td')[5].querySelector('.badge');
  expect(enabledBadge?.textContent?.trim()).toBe('Enabled');
  expect(enabledBadge?.classList.contains('success')).toBe(true);
  const disabledBadge = globalRow.querySelectorAll('td')[5].querySelector('.badge');
  expect(disabledBadge?.textContent?.trim()).toBe('Disabled');
  expect(disabledBadge?.classList.contains('success')).toBe(false);
});
