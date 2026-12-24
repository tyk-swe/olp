import { expect, it } from 'vitest';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import ObservabilityPanel from './ObservabilityPanel.svelte';
import { exportSink } from './test/fixtures';

const projectId = '00000000-0000-4000-8000-000000000020';

it('shows a retryable error when project memberships fail and restores edit controls on retry', async () => {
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

  // Sink table loads, but project edit controls remain disabled/hidden while memberships failed.
  await eventually(() => expect(target.textContent).toContain('Project telemetry sink'));
  expect(findButton(target, 'Edit')).toBeUndefined();
  expect(findButton(target, 'Delete')).toBeUndefined();

  membershipsAvailable = true;
  clickButton(target, 'Retry');

  await eventually(() => expect(findButton(target, 'Edit')).toBeDefined());
  expect(findButton(target, 'Delete')).toBeDefined();
  expect(target.querySelector('[role="alert"]')).toBeNull();
});
