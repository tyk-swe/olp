import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { tick } from 'svelte';
import { afterEach, describe, expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState } from '#test/mount.js';
import Overview from './Overview.svelte';
import { markFirstRequestVerified, resetFirstRequestVerification } from './setupVerification.svelte.js';

afterEach(() => {
  resetFirstRequestVerification();
});

const emptyTraffic = {
  summary: {
    request_count: 0,
    total_tokens: 0,
    estimated_cost: '0',
    priced_request_count: 0,
    unpriced_request_count: 0,
    partial_request_count: 0
  },
  points: []
};

describe('Overview setup checklist', () => {
  it('keeps the full four-step checklist visible when a route is active without a usable API key', async () => {
    serve(
      routes({
        'GET /api/v1/auth/capabilities': {
          local_login_enabled: true,
          oidc_login_enabled: false,
          limits_enforced: true
        },
        'GET /api/v1/overview': { active_providers: 1, enabled_models: 3, active_routes: 1, usable_api_key: false },
        'GET /api/v1/requests': { items: [] }
      }),
      ['read', 'configure', 'keys', 'playground', 'usage']
    );

    const { target } = mountWithState(Overview, {}, { attach: true });

    await eventually(() => expect(target.textContent).toContain('2 of 4 complete'));
    expect(target.textContent).toContain('Set up your gateway');
    expect(target.textContent).toContain('Send a test request');
    expect(target.querySelector('a.button-primary[href$="/keys/new"]')?.textContent?.trim()).toContain(
      'Create an API key'
    );
    expect(findButton(target, 'Hide checklist')).toBeUndefined();
  });

  it('offers a collapse toggle once an active route and usable API key exist', async () => {
    serve(
      routes({
        'GET /api/v1/auth/capabilities': {
          local_login_enabled: true,
          oidc_login_enabled: false,
          limits_enforced: true
        },
        'GET /api/v1/overview': { active_providers: 1, enabled_models: 1, active_routes: 1, usable_api_key: true },
        'GET /api/v1/requests': { items: [] },
        'GET /api/v1/usage/summary': emptyTraffic.summary,
        'GET /api/v1/usage/time-series': { items: [] }
      }),
      ['read', 'configure', 'keys', 'playground', 'usage']
    );

    const { target } = mountWithState(Overview, {}, { attach: true });

    await eventually(() => expect(target.textContent).toContain('3 of 4 complete'));
    const hideButton = findButton(target, 'Hide checklist')!;
    expect(hideButton).toBeDefined();

    hideButton.focus();
    hideButton.click();
    await eventually(() => expect(findButton(target, 'Show checklist')).toBeDefined());
    await tick();
    expect(target.textContent).not.toContain('3 of 4 complete');
    expect(document.activeElement).toBe(findButton(target, 'Show checklist'));

    const showButton = findButton(target, 'Show checklist')!;
    showButton.focus();
    showButton.click();
    await eventually(() => expect(target.textContent).toContain('3 of 4 complete'));
    await tick();
    expect(document.activeElement).toBe(findButton(target, 'Hide checklist'));
  });

  it('completes step 4 from the persisted client verification flag even when request history is disabled', async () => {
    markFirstRequestVerified();
    serve(
      routes({
        'GET /api/v1/auth/capabilities': {
          local_login_enabled: true,
          oidc_login_enabled: false,
          limits_enforced: false
        },
        'GET /api/v1/overview': { active_providers: 1, enabled_models: 1, active_routes: 1, usable_api_key: true }
      }),
      ['read', 'configure', 'keys', 'playground', 'usage']
    );

    const { target } = mountWithState(Overview, {}, { attach: true });

    await eventually(() => expect(target.textContent).toContain('Active routes'));
    expect(target.textContent).not.toContain('Set up your gateway');
    expect(target.textContent).not.toContain('Send a test request');
  });

  it('shows a permission-gated Import LiteLLM config link on step 1 only while step 1 is incomplete', async () => {
    serve(
      routes({
        'GET /api/v1/auth/capabilities': {
          local_login_enabled: true,
          oidc_login_enabled: false,
          limits_enforced: false
        },
        'GET /api/v1/overview': { active_providers: 0, enabled_models: 0, active_routes: 0, usable_api_key: false }
      }),
      ['read', 'configure']
    );

    const operator = mountWithState(Overview, {}, { attach: true });
    await eventually(() =>
      expect(
        operator.target.querySelector('a[href$="/settings/configuration?format=litellm"]')?.textContent?.trim()
      ).toBe('Import LiteLLM config')
    );
    expect(
      operator.target.querySelector('a[href$="/settings/configuration?format=portkey"]')?.textContent?.trim()
    ).toBe('Import Portkey config');

    serve(
      routes({
        'GET /api/v1/auth/capabilities': {
          local_login_enabled: true,
          oidc_login_enabled: false,
          limits_enforced: false
        },
        'GET /api/v1/overview': { active_providers: 0, enabled_models: 0, active_routes: 0, usable_api_key: false }
      }),
      ['read']
    );

    const viewer = mountWithState(Overview, {}, { attach: true });
    await eventually(() => expect(viewer.target.textContent).toContain('0 of 4 complete'));
    expect(viewer.target.querySelector('a[href*="format=litellm"]')).toBeNull();
    expect(viewer.target.querySelector('a[href*="format=portkey"]')).toBeNull();
  });

  it('opens the multi-SDK Quickstart dialog from the Client endpoint bar and step 4 of the checklist', async () => {
    serve(
      routes({
        'GET /api/v1/auth/capabilities': {
          local_login_enabled: true,
          oidc_login_enabled: false,
          limits_enforced: true
        },
        'GET /api/v1/overview': { active_providers: 1, enabled_models: 1, active_routes: 1, usable_api_key: true },
        'GET /api/v1/requests': { items: [] },
        'GET /api/v1/routes': {
          items: [
            {
              id: 'route-1',
              slug: 'overview-chat',
              etag: 'etag-1',
              state: 'active',
              project_id: null,
              revision_count: 1,
              latest_revision: {
                revision: 1,
                operations: ['generation'],
                targets: [],
                activated_at: '2026-01-01T00:00:00Z'
              }
            }
          ]
        },
        'GET /api/v1/catalog': {
          items: [
            {
              id: 'overview-chat',
              samples: [
                {
                  sdk: 'openai',
                  operation: 'generation',
                  code: 'response = client.chat.completions.create(model="overview-chat", messages=[])'
                }
              ]
            }
          ]
        }
      }),
      ['read', 'configure', 'keys', 'playground', 'usage']
    );

    const { target } = mountWithState(Overview, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('3 of 4 complete'));

    const step4Quickstart = findButton(target.querySelector('.checklist')!, 'Quickstart');
    expect(step4Quickstart).toBeDefined();
    const endpointQuickstart = findButton(target.querySelector('.endpoint')!, 'Quickstart');
    expect(endpointQuickstart).toBeDefined();

    step4Quickstart!.click();
    await eventually(() => expect(target.querySelector('dialog[open] pre')?.textContent).toContain('overview-chat'));
    expect(target.querySelector('dialog[open] pre')?.textContent).toContain('$OLP_API_KEY');
    expect(target.querySelector('dialog[open]')?.textContent).toContain('OpenAI TypeScript');
    expect(target.querySelector('dialog[open]')?.textContent).toContain('Vercel AI SDK');
  });
});

describe('Overview recent requests table', () => {
  it('exposes full route slugs via title and aria-label alongside status badges and arrow icons', async () => {
    const longRoute = 'prod-customer-support-claude-3-7-sonnet-20250219';
    serve(
      routes({
        'GET /api/v1/auth/capabilities': {
          local_login_enabled: true,
          oidc_login_enabled: false,
          limits_enforced: true
        },
        'GET /api/v1/overview': { active_providers: 1, enabled_models: 2, active_routes: 2, usable_api_key: true },
        'GET /api/v1/usage/summary': emptyTraffic.summary,
        'GET /api/v1/usage/time-series': { items: [] },
        'GET /api/v1/requests': {
          items: [
            {
              id: 'req-1',
              route: longRoute,
              operation: 'generation',
              surface: 'openai',
              status_code: 503,
              error_class: 'upstream_unavailable',
              total_latency_ms: 142,
              started_at: '2026-12-24T21:58:00Z'
            },
            {
              id: 'req-2',
              route: 'code-review-gpt-4o-mini',
              operation: 'generation',
              surface: 'anthropic',
              status_code: 402,
              error_class: 'budget_exceeded',
              total_latency_ms: 38,
              started_at: '2026-12-24T21:50:00Z'
            }
          ]
        }
      }),
      ['read', 'usage']
    );

    const { target } = mountWithState(Overview, {}, { attach: true });

    await eventually(() => expect(target.querySelectorAll('.recent-table tbody tr')).toHaveLength(2));

    const links = [...target.querySelectorAll<HTMLAnchorElement>('.recent-table td.route a.table-link')];
    expect(links).toHaveLength(2);
    expect(links[0]?.getAttribute('title')).toBe(longRoute);
    expect(links[0]?.getAttribute('aria-label')).toContain(`View timeline for ${longRoute}`);
    expect(links[0]?.querySelector('code')?.textContent).toBe(longRoute);
    expect(links[0]?.querySelector('svg')).not.toBeNull();

    const badges = [...target.querySelectorAll('.recent-table td.status .badge')].map((el) => el.textContent?.trim());
    expect(badges).toEqual(['503 upstream unavailable', '402 budget exceeded']);

    const latencies = [...target.querySelectorAll('.recent-table td.latency')].map((el) => el.textContent?.trim());
    expect(latencies).toEqual(['142 ms', '38 ms']);
  });

  it('enforces minimum table width, single-line badges, and route truncation in stylesheets', () => {
    const tablesCss = readFileSync(join(process.cwd(), 'src/styles/tables.css'), 'utf8');
    const activitySvelte = readFileSync(
      join(process.cwd(), 'src/lib/features/overview/OverviewActivity.svelte'),
      'utf8'
    );

    expect(tablesCss).toMatch(/:is\([^)]*\.recent-table[^)]*\)\s+\.data-table\s*\{[^}]*min-width:\s*42rem/s);
    expect(activitySvelte).not.toMatch(/\.status\s+:global\(\.badge\)\s*\{[^}]*white-space:\s*normal/s);
    expect(activitySvelte).not.toMatch(/\.status\s+:global\(\.badge\)\s*\{[^}]*overflow-wrap:\s*anywhere/s);
    expect(activitySvelte).toMatch(/\.route\s+code\s*\{[^}]*text-overflow:\s*ellipsis/s);
    expect(activitySvelte).toMatch(/\.route\s+code\s*\{[^}]*white-space:\s*nowrap/s);
    expect(activitySvelte).toMatch(/@media\s*\(max-width:\s*40rem\)[\s\S]*min-width:\s*min\(/);
  });
});
