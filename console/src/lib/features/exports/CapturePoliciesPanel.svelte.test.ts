import { expect, it, vi } from 'vitest';
import { toasts } from '#lib/components/toasts.svelte.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import CapturePoliciesPanel from './CapturePoliciesPanel.svelte';
import { capturePolicy } from './test/fixtures';

const policy = capturePolicy();
const captureSinks = { items: [{ export_sink_id: policy.sink, name: 'Capture', type: 'https' }] };

it('keeps the stored expiry when an edit leaves the expiry picker untouched', async () => {
  const patched = vi.fn();
  const toggle = Promise.withResolvers<Response>();
  serve(
    routes({
      'GET /api/v1/observability/capture': { enabled: true, etag: 'configuration' },
      'GET /api/v1/observability/capture-policies': { items: [policy] },
      'GET /api/v1/observability/capture-sinks': captureSinks,
      'PATCH /api/v1/observability/capture-policies/*': async (request, [id]) => {
        const body = await request.json();
        patched(id, body);
        return body.enabled === false ? toggle.promise : policy;
      }
    }),
    ['read', 'settings']
  );
  mountWithState(
    CapturePoliciesPanel,
    { canManageInstallation: true, canManageProjects: true, canMutate: () => true, ownerOnly: true },
    { attach: true }
  );
  const button = (label: string) => findButton(document, label);

  await eventually(() => expect(button('Edit')).toBeDefined());
  clickButton(document, 'Edit');
  await eventually(() => expect(button('Save capture policy')?.disabled).toBe(false));
  clickButton(document, 'Save capture policy');
  await eventually(() => expect(patched).toHaveBeenCalledOnce());
  const [id, body] = patched.mock.calls[0];
  expect(id).toBe(policy.id);
  expect(body).toMatchObject({ sink: policy.sink, sample_ratio: '0.5' });
  expect(body).not.toHaveProperty('expires_at');

  await eventually(() => expect(button('Disable')?.disabled).toBe(false));
  clickButton(document, 'Disable');
  await eventually(() => expect(patched).toHaveBeenCalledTimes(2));
  expect(button('Disable')?.disabled).toBe(true);
  expect(button('Delete')?.disabled).toBe(true);
  toggle.resolve(json({ ...policy, enabled: false }));
  await eventually(() => expect(button('Delete')?.disabled).toBe(false));
});

it('finishes a policy save that is still running when its editor closes', async () => {
  const update = Promise.withResolvers<Response>();
  serve(
    routes({
      'GET /api/v1/observability/capture': { enabled: true, etag: 'configuration' },
      'GET /api/v1/observability/capture-policies': { items: [policy] },
      'GET /api/v1/observability/capture-sinks': captureSinks,
      'PATCH /api/v1/observability/capture-policies/*': () => update.promise
    }),
    ['read', 'settings']
  );
  mountWithState(
    CapturePoliciesPanel,
    { canManageInstallation: true, canManageProjects: true, canMutate: () => true, ownerOnly: true },
    { attach: true }
  );

  await eventually(() => clickButton(document, 'Edit'));
  await eventually(() => expect(findButton(document, 'Save capture policy')?.disabled).toBe(false));
  clickButton(document, 'Save capture policy');
  await eventually(() => expect(findButton(document, 'Saving…')).toBeDefined());
  document.querySelector('dialog')?.close();
  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(findButton(document, 'Delete')?.disabled).toBe(true);
  update.resolve(json(policy));

  await eventually(() => expect(toasts.items.map(({ message }) => message)).toEqual(['Capture policy updated']));
  expect(findButton(document, 'Delete')?.disabled).toBe(false);
});

it('drops a refused edit from the panel once the editor is cancelled', async () => {
  serve(
    routes({
      'GET /api/v1/observability/capture': { enabled: true, etag: 'configuration' },
      'GET /api/v1/observability/capture-policies': { items: [policy] },
      'GET /api/v1/observability/capture-sinks': captureSinks
    }),
    ['read', 'settings']
  );
  const { target } = mountWithState(
    CapturePoliciesPanel,
    { canManageInstallation: true, canManageProjects: true, canMutate: () => true, ownerOnly: true },
    { attach: true }
  );

  await eventually(() => clickButton(target, 'Edit'));
  setFieldValue(findControl(target, 'Max bytes'), '');
  clickButton(target, 'Save capture policy');
  await eventually(() => expect(target.textContent).toContain('Max bytes must be a positive integer.'));
  clickButton(target, 'Cancel');

  await eventually(() => expect(document.querySelector('dialog')).toBeNull());
  expect(target.textContent).not.toContain('Max bytes must be a positive integer.');
});

it('starts a new capture policy with defaults after editing a scoped policy', async () => {
  const project = { id: '00000000-0000-4000-8000-000000000023', name: 'Project' };
  const created = vi.fn();
  serve(
    routes({
      'GET /api/v1/observability/capture': { enabled: true, etag: 'configuration' },
      'GET /api/v1/observability/capture-policies': { items: [{ ...policy, project_id: project.id }] },
      'POST /api/v1/observability/capture-policies': async (request) => {
        created(await request.json());
        return json(policy, 201);
      },
      'GET /api/v1/observability/capture-sinks': captureSinks,
      'GET /api/v1/projects': { items: [project] }
    }),
    ['read', 'settings']
  );
  const { target } = mountWithState(
    CapturePoliciesPanel,
    { canManageInstallation: true, canManageProjects: true, canMutate: () => true, ownerOnly: true },
    { attach: true }
  );
  await eventually(() => clickButton(target, 'Edit'));
  clickButton(target, 'Cancel');
  clickButton(target, 'New policy');
  const sink = findControl(target, 'Sink', HTMLSelectElement);
  setFieldValue(sink, policy.sink);
  clickButton(target, 'Create capture policy');
  await eventually(() =>
    expect(created).toHaveBeenCalledWith(
      expect.objectContaining({ project_id: null, include: ['input', 'output'], max_bytes: 65536 })
    )
  );
});
