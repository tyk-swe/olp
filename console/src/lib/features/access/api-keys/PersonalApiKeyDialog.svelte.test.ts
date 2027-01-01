import { flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import type { ProjectMembership, SelfServiceKeysPolicy } from '#lib/domain/projects/api.js';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import PersonalApiKeyDialog from './PersonalApiKeyDialog.svelte';

function makePolicy(overrides: Partial<SelfServiceKeysPolicy> = {}): SelfServiceKeysPolicy {
  return {
    enabled: true,
    allow_all_routes: false,
    allowed_routes: [],
    allowed_route_groups: [],
    daily_cost_limit: null,
    weekly_cost_limit: null,
    monthly_cost_limit: null,
    default_daily_cost_limit: null,
    default_weekly_cost_limit: null,
    default_monthly_cost_limit: null,
    max_expiry_days: null,
    max_active_keys_per_user: null,
    ...overrides
  };
}

function makeMembershipsState(
  initial: {
    data?: ProjectMembership[];
    isPending?: boolean;
    isError?: boolean;
    isFetching?: boolean;
    error?: unknown;
    refetch?: () => Promise<unknown>;
  } = {}
) {
  const state = $state({
    data: initial.data,
    isPending: initial.isPending ?? false,
    isError: initial.isError ?? false,
    isFetching: initial.isFetching ?? false,
    error: initial.error ?? null,
    refetch: initial.refetch ?? vi.fn(async () => ({}))
  });
  return state;
}

it('shows a loading skeleton instead of the unassigned-projects callout while memberships are pending', () => {
  serve(routes({}), ['read', 'keys']);
  const memberships = makeMembershipsState({ isPending: true });

  const { target } = mountWithState(
    PersonalApiKeyDialog,
    { memberships, onClose: vi.fn(), onCreated: vi.fn() },
    { attach: true }
  );

  expect(target.querySelector('.skeleton[role="status"]')?.textContent).toContain('Loading projects…');
  expect(target.textContent).not.toContain('You are not assigned to any projects yet');
  expect(findButton(target, 'Create personal key')?.disabled).toBe(true);
});

it('shows QueryError with a working Retry button when memberships fail and recovers after retry', async () => {
  const projA: ProjectMembership = { id: 'proj-a', name: 'Production Inference', role: 'viewer' };
  serve(routes({ 'GET /api/v1/projects/proj-a/self-service-keys-policy': { policy: makePolicy() } }), ['read', 'keys']);

  const retryDeferred = Promise.withResolvers<void>();
  const refetch = vi.fn(async () => {
    memberships.isFetching = true;
    await retryDeferred.promise;
    memberships.data = [projA];
    memberships.isError = false;
    memberships.error = null;
    memberships.isFetching = false;
  });

  const memberships = makeMembershipsState({
    isError: true,
    error: new Error('Memberships service unavailable'),
    refetch
  });

  const { target } = mountWithState(
    PersonalApiKeyDialog,
    { memberships, onClose: vi.fn(), onCreated: vi.fn() },
    { attach: true }
  );

  expect(target.textContent).toContain('Memberships service unavailable');
  expect(target.textContent).not.toContain('You are not assigned to any projects yet');
  const retryButton = findButton(target, 'Retry');
  expect(retryButton).toBeDefined();
  expect(retryButton?.disabled).toBe(false);

  retryButton!.click();
  flushSync();

  expect(refetch).toHaveBeenCalledTimes(1);
  expect(retryButton?.disabled).toBe(true);
  expect(retryButton?.getAttribute('aria-busy')).toBe('true');

  retryDeferred.resolve();
  await eventually(() => {
    const projectSelect = findControl(target, 'Project', HTMLSelectElement);
    expect(projectSelect.value).toBe('proj-a');
    expect(findButton(target, 'Create personal key')?.disabled).toBe(false);
  });
});

it('shows the unassigned-projects callout only when memberships succeed with zero projects', () => {
  serve(routes({}), ['read', 'keys']);
  const memberships = makeMembershipsState({ data: [], isPending: false, isError: false });

  const { target } = mountWithState(
    PersonalApiKeyDialog,
    { memberships, onClose: vi.fn(), onCreated: vi.fn() },
    { attach: true }
  );

  expect(target.textContent).toContain('You are not assigned to any projects yet');
  expect(findButton(target, 'Create personal key')?.disabled).toBe(true);
});

it('recovers from a guardrail fetch error via QueryError Retry and disables Retry while fetching', async () => {
  const projA: ProjectMembership = { id: 'proj-a', name: 'Production Inference', role: 'viewer' };
  const projB: ProjectMembership = { id: 'proj-b', name: 'Staging Sandbox', role: 'viewer' };
  let attempts = 0;
  const retryFetch = Promise.withResolvers<Response>();

  serve(
    routes({
      'GET /api/v1/projects/proj-a/self-service-keys-policy': () => {
        attempts += 1;
        if (attempts === 1) return problem(503, 'Service unavailable');
        return retryFetch.promise;
      }
    }),
    ['read', 'keys']
  );

  const memberships = makeMembershipsState({ data: [projA, projB] });
  const { target } = mountWithState(
    PersonalApiKeyDialog,
    { memberships, onClose: vi.fn(), onCreated: vi.fn() },
    { attach: true }
  );

  await eventually(() => {
    expect(target.textContent).toContain('Service unavailable');
    expect(target.textContent).toContain('Switch to another project above or retry to load guardrails.');
  });
  expect(findButton(target, 'Create personal key')?.disabled).toBe(true);

  const retryButton = findButton(target, 'Retry');
  expect(retryButton).toBeDefined();
  expect(retryButton?.disabled).toBe(false);

  retryButton!.click();
  flushSync();

  await eventually(() => {
    expect(target.querySelector('.skeleton[role="status"]')?.textContent).toContain(
      'Loading project self-service guardrails'
    );
    expect(findButton(target, 'Create personal key')?.disabled).toBe(true);
  });

  retryFetch.resolve(json({ policy: makePolicy({ allowed_routes: ['chat-prod'] }) }));

  await eventually(() => {
    expect(target.textContent).toContain('Project guardrails');
    expect(findButton(target, 'Create personal key')?.disabled).toBe(false);
  });
  expect(attempts).toBe(2);
});

it('disables the guardrail QueryError Retry button while a refetch error is actively fetching', async () => {
  const projA: ProjectMembership = { id: 'proj-a', name: 'Production Inference', role: 'viewer' };
  let attempts = 0;
  const retryFetch = Promise.withResolvers<Response>();

  serve(
    routes({
      'GET /api/v1/projects/proj-a/self-service-keys-policy': () => {
        attempts += 1;
        if (attempts === 1) return json({ policy: makePolicy({ allowed_routes: ['chat-prod'] }) });
        if (attempts === 2) return problem(503, 'Temporary gateway outage');
        return retryFetch.promise;
      }
    }),
    ['read', 'keys']
  );

  const memberships = makeMembershipsState({ data: [projA] });
  const { target, client } = mountWithState(
    PersonalApiKeyDialog,
    { memberships, onClose: vi.fn(), onCreated: vi.fn() },
    { attach: true }
  );

  await eventually(() => expect(target.textContent).toContain('Project guardrails'));

  // Trigger a background refetch that fails so status stays 'error' while cached data exists.
  await client.refetchQueries({ queryKey: ['projects', 'self-service-keys-policy', 'proj-a'] });

  await eventually(() => {
    expect(target.textContent).toContain('Temporary gateway outage');
    expect(findButton(target, 'Retry')?.disabled).toBe(false);
  });

  findButton(target, 'Retry')!.click();
  flushSync();

  await eventually(() => {
    const retryButton = findButton(target, 'Retry');
    expect(retryButton?.disabled).toBe(true);
    expect(retryButton?.getAttribute('aria-busy')).toBe('true');
  });

  retryFetch.resolve(json({ policy: makePolicy({ allowed_routes: ['chat-prod'] }) }));
  await eventually(() => expect(target.textContent).toContain('Project guardrails'));
});

it('resets route selections and mutation errors on project switch while preserving key name and normalizing payload', async () => {
  const projA: ProjectMembership = { id: 'proj-a', name: 'Unrestricted Project', role: 'viewer' };
  const projB: ProjectMembership = { id: 'proj-b', name: 'Restricted Project', role: 'viewer' };
  let submittedBody: Record<string, unknown> | null = null;
  const onCreated = vi.fn();

  serve(
    routes({
      'GET /api/v1/projects/proj-a/self-service-keys-policy': {
        policy: makePolicy({ allow_all_routes: true, allowed_routes: ['route-a'], allowed_route_groups: ['group-a'] })
      },
      'GET /api/v1/projects/proj-b/self-service-keys-policy': {
        policy: makePolicy({ allow_all_routes: false, allowed_routes: ['route-b'], allowed_route_groups: [] })
      },
      'POST /api/v1/personal-api-keys': async (request) => {
        submittedBody = (await request.json()) as Record<string, unknown>;
        return json({ id: 'key-1', etag: 'etag-1', lookup_id: 'lk-1', secret: 'olp_lk-1_secret' });
      }
    }),
    ['read', 'keys']
  );

  const memberships = makeMembershipsState({ data: [projA, projB] });
  const { target } = mountWithState(
    PersonalApiKeyDialog,
    { memberships, onClose: vi.fn(), onCreated },
    { attach: true }
  );

  await eventually(() => expect(findControl(target, 'Allow all project routes')).toBeInstanceOf(HTMLInputElement));

  // Trigger a validation error first to confirm project switch clears mutation errors too.
  submitForm(target);
  await eventually(() => expect(target.textContent).toContain('Enter a name for this personal API key.'));

  const nameInput = findControl(target, 'Key name');
  setFieldValue(nameInput, 'local-dev-key');

  const routesInput = findControl(target, 'Allowed routes (optional)');
  setFieldValue(routesInput, 'route-a');

  const groupsInput = findControl(target, 'Allowed route groups (optional)');
  setFieldValue(groupsInput, 'group-a');

  const allowAllCheckbox = findControl(target, 'Allow all project routes');
  allowAllCheckbox.click();
  flushSync();
  expect(allowAllCheckbox.checked).toBe(true);

  // Switch from unrestricted Project A to restricted Project B.
  const projectSelect = findControl(target, 'Project', HTMLSelectElement);
  setFieldValue(projectSelect, 'proj-b');

  await eventually(() => {
    const nextRoutesInput = findControl(target, 'Allowed routes (optional)');
    expect(nextRoutesInput.value).toBe('');
    expect(target.textContent).not.toContain('Allow all project routes');
    expect(target.textContent).not.toContain('Allowed route groups (optional)');
  });

  // Key name is preserved and previous validation errors are cleared.
  expect(findControl(target, 'Key name').value).toBe('local-dev-key');
  expect(target.textContent).not.toContain('Enter a name for this personal API key.');

  // Submit against Project B and verify normalized payload.
  clickButton(target, 'Create personal key');

  await eventually(() => expect(onCreated).toHaveBeenCalledTimes(1));
  expect(submittedBody).toMatchObject({
    project_id: 'proj-b',
    name: 'local-dev-key',
    allow_all_routes: false,
    allowed_routes: [],
    allowed_route_groups: []
  });
});
