import { afterEach, expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ApiKeyInventory from './ApiKeyInventory.svelte';
import { apiKeyList } from './apiKeyListState';
import { apiKey } from './test/fixtures';

const pageState = vi.hoisted(() => ({ url: new URL('http://console.test/keys') }));

let reactiveUrl = $state(pageState.url);

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return reactiveUrl;
    }
  }
}));

vi.mock('$app/navigation', () => ({
  goto: vi.fn(async (destination: string) => {
    reactiveUrl = new URL(destination, 'http://console.test');
  })
}));

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

const capabilities = { local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true };

afterEach(() => {
  reactiveUrl = new URL('http://console.test/keys');
});

it('announces settled API key filter counts and empty states while suppressing placeholder fetches', async () => {
  const pausedFetch = Promise.withResolvers<Response>();
  const activeKey1 = apiKey({ id: 'k1', lookup_id: 'l1', name: 'prod-key', etag: 'e1' });
  const activeKey2 = apiKey({ id: 'k2', lookup_id: 'l2', name: 'staging-key', etag: 'e2' });

  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      'GET /api/v1/project-memberships': { items: [] },
      'GET /api/v1/users': { items: [] },
      'GET /api/v1/api-keys': (request) => {
        const status = new URL(request.url).searchParams.get('status');
        if (status === 'paused') return pausedFetch.promise;
        if (status === 'active') return json({ items: [activeKey1] });
        if (status === 'revoked') return json({ items: [] });
        return json({ items: [activeKey1, activeKey2] });
      }
    }),
    ['read', 'keys']
  );

  const listState = $state(apiKeyList.empty());
  const { target } = mountWithState(
    ApiKeyInventory,
    { listState, canManage: true, onSecret: vi.fn() },
    { attach: true }
  );

  // Persistent sr-only status element is mounted before any filter changes and silent on initial load.
  const statusRegion = target.querySelector('p.sr-only[role="status"]');
  expect(statusRegion).not.toBeNull();
  expect(statusRegion?.getAttribute('aria-atomic')).toBe('true');

  await eventually(() => expect(target.textContent).toContain('prod-key'));
  expect(statusRegion?.textContent).toBe('');

  // Switching to a pending filtered query suppresses the count while placeholder data is updating.
  const statusSelect = findControl(target, 'Status', HTMLSelectElement);
  setFieldValue(statusSelect, 'paused');
  await eventually(() => expect(target.querySelector('.updating[role="status"]')?.textContent).toBe('Updating…'));
  expect(statusRegion?.textContent).toBe('');

  // Resolving the filtered query announces the settled count.
  pausedFetch.resolve(json({ items: [activeKey1, activeKey2] }));
  await eventually(() => expect(statusRegion?.textContent).toBe('2 matching API keys'));

  // Singular match announces singular count.
  setFieldValue(statusSelect, 'active');
  await eventually(() => expect(statusRegion?.textContent).toBe('1 matching API key'));

  // Zero-match filter announces empty-filter message.
  setFieldValue(statusSelect, 'revoked');
  await eventually(() => expect(statusRegion?.textContent).toBe('No matching API keys'));
});

it('shows a total-only cap and differentiates configured and applied throttling', async () => {
  const base = apiKey().budget;
  const configured = apiKey({
    id: 'configured',
    name: 'Ready key',
    budget: {
      ...base,
      enforcement_mode: 'throttle',
      enforcement_state: 'normal',
      total: { accrued: '5', limit: '10', budget_duration: null, window_ends_at: '2100-01-01T00:00:00Z' }
    }
  });
  const active = apiKey({
    id: 'active',
    name: 'Limited key',
    budget: {
      ...base,
      enforcement_mode: 'throttle',
      enforcement_state: 'throttled',
      applied_throttle_percent: 30,
      total: {
        accrued: '12',
        limit: '10',
        effective_limit: '12',
        budget_duration: '3d',
        window_ends_at: '2026-01-04T00:00:00Z',
        rollover_adjustment: '2'
      }
    }
  });
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      'GET /api/v1/project-memberships': { items: [] },
      'GET /api/v1/users': { items: [] },
      'GET /api/v1/api-keys': { items: [configured, active] }
    }),
    ['read', 'keys']
  );
  const { target } = mountWithState(
    ApiKeyInventory,
    { listState: apiKeyList.empty(), canManage: true, onSecret: vi.fn() },
    { attach: true }
  );
  await eventually(() => expect(target.textContent).toContain('Throttled · 30%'));
  expect(target.textContent).toContain('Throttle configured · normal rates');
  expect(target.textContent).toContain('Lifetime 5.00 / 10.00');
  expect(target.textContent).toContain('Total (3d) 12.00 / 12.00');
  expect(target.textContent).toContain('Rollover credit 2.00');
  expect(target.textContent).not.toContain('No cost budget');
});

it('displays pending rotated secret badge and claims the secret once', async () => {
  const claimable = apiKey({
    id: 'k-auto',
    lookup_id: 'lk-new',
    name: 'auto-rotated-key',
    etag: 'e-auto',
    auto_rotate: true,
    auto_rotate_overlap_seconds: 3600,
    rotation_interval_days: 30,
    rotation_due_at: '2026-06-01T00:00:00Z',
    rotated_secret_claim_expires_at: '2026-05-02T00:00:00Z'
  });
  const claimedPayload = {
    id: 'k-auto',
    etag: 'e-auto',
    lookup_id: 'lk-new',
    secret: 'olp_lk-new_claimed-once-secret',
    rotated_at: '2026-05-01T00:00:00Z',
    overlap_expires_at: '2026-05-02T00:00:00Z'
  };
  let claimed = false;
  const onSecret = vi.fn();
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      'GET /api/v1/project-memberships': { items: [] },
      'GET /api/v1/users': { items: [] },
      'GET /api/v1/api-keys': () =>
        json({ items: [claimed ? { ...claimable, rotated_secret_claim_expires_at: null } : claimable] }),
      'POST /api/v1/api-keys/k-auto/claim-rotated-secret': () => {
        claimed = true;
        return json(claimedPayload);
      }
    }),
    ['read', 'keys']
  );

  const { target } = mountWithState(
    ApiKeyInventory,
    { listState: apiKeyList.empty(), canManage: true, onSecret },
    { attach: true }
  );

  await eventually(() => expect(target.textContent).toContain('Rotated secret ready'));
  const menuTrigger = target.querySelector<HTMLButtonElement>('button[aria-label="Actions for auto-rotated-key"]');
  expect(menuTrigger).not.toBeNull();
  menuTrigger!.click();

  let claimButton: HTMLButtonElement | undefined;
  await eventually(() => {
    claimButton = Array.from(document.querySelectorAll<HTMLButtonElement>('button')).find(
      (btn) => btn.textContent?.trim() === 'Claim rotated secret'
    );
    expect(claimButton).toBeDefined();
  });
  claimButton!.click();

  await eventually(() => expect(onSecret).toHaveBeenCalledWith(claimedPayload, claimable, 'rotated'));
  await eventually(() => expect(target.textContent).not.toContain('Rotated secret ready'));
});

it('forwards memberships pending, error, and retry state into the personal API key dialog', async () => {
  const firstMemberships = Promise.withResolvers<Response>();
  let membershipsAttempts = 0;

  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      'GET /api/v1/users': { items: [] },
      'GET /api/v1/api-keys': { items: [] },
      'GET /api/v1/project-memberships': () => {
        membershipsAttempts += 1;
        if (membershipsAttempts === 1) return firstMemberships.promise;
        return json({ items: [{ id: 'proj-1', name: 'Production Inference', role: 'viewer' }] });
      },
      'GET /api/v1/projects/proj-1/self-service-keys-policy': {
        policy: {
          enabled: true,
          allow_all_routes: false,
          allowed_routes: ['chat'],
          allowed_route_groups: [],
          daily_cost_limit: null,
          weekly_cost_limit: null,
          monthly_cost_limit: null,
          default_daily_cost_limit: null,
          default_weekly_cost_limit: null,
          default_monthly_cost_limit: null,
          max_expiry_days: null,
          max_active_keys_per_user: null
        }
      }
    }),
    ['read', 'keys']
  );

  const { target } = mountWithState(
    ApiKeyInventory,
    { listState: apiKeyList.empty(), canManage: false, canSelfServe: true, onSecret: vi.fn() },
    { attach: true }
  );

  const openButton = Array.from(target.querySelectorAll<HTMLButtonElement>('button')).find(
    (btn) => btn.textContent?.trim() === 'New personal key'
  );
  expect(openButton).toBeDefined();
  openButton!.click();

  await eventually(() => {
    expect(target.querySelector('.skeleton[role="status"]')?.textContent).toContain('Loading projects…');
    expect(target.textContent).not.toContain('You are not assigned to any projects yet');
  });

  firstMemberships.resolve(
    new Response(JSON.stringify({ title: 'Memberships unavailable', status: 503 }), {
      status: 503,
      headers: { 'Content-Type': 'application/json' }
    })
  );

  let retryButton: HTMLButtonElement | undefined;
  await eventually(() => {
    expect(target.textContent).toContain('Memberships unavailable');
    retryButton = Array.from(target.querySelectorAll<HTMLButtonElement>('button')).find(
      (btn) => btn.textContent?.trim() === 'Retry'
    );
    expect(retryButton).toBeDefined();
  });

  retryButton!.click();

  await eventually(() => {
    const dialog = target.querySelector('dialog');
    expect(dialog).not.toBeNull();
    const projectSelect = findControl(dialog!, 'Project', HTMLSelectElement);
    expect(projectSelect.value).toBe('proj-1');
    expect(dialog!.textContent).toContain('Project guardrails');
  });
});
