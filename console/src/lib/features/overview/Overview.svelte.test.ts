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
  });
});
