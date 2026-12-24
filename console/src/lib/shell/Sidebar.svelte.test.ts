import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { SessionUser } from '#lib/session/api.js';
import { MANAGEMENT_RULES, type Requirement } from '#lib/management/requirements.js';
import { json, serve } from '#lib/session/test/transport.js';
import { createSidebarState } from '#lib/shell/sidebarState.svelte.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';

const navigation = vi.hoisted(() => ({ url: new URL('http://console.test/') }));

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return navigation.url;
    }
  }
}));

const { default: Sidebar } = await import('./Sidebar.svelte');

const everyOperation = [
  ...new Set(
    MANAGEMENT_RULES.flatMap((requirement: Requirement) =>
      requirement.alternatives.flatMap((alternative) => alternative.operations)
    )
  )
];

const ownerUser: SessionUser = {
  id: 'u-1',
  email: 'alex@example.com',
  display_name: 'Alex Chen',
  role: 'owner',
  access_scope: 'global',
  operations: everyOperation
};

function mockCapabilities(overrides: Record<string, boolean> = {}) {
  serve((request) => {
    const pathname = new URL(request.url).pathname;
    if (pathname === '/api/v1/auth/capabilities') {
      return json({
        local_login_enabled: true,
        oidc_login_enabled: false,
        agents_active: false,
        code_mode_active: false,
        ...overrides
      });
    }
    return json({});
  });
}

function mountSidebar() {
  return mountWithState(Sidebar, {
    user: ownerUser,
    signingOut: false,
    onSignOut: vi.fn(),
    onSearch: vi.fn(),
    sidebarState: createSidebarState({ storage: () => localStorage })
  });
}

describe('Sidebar', () => {
  beforeEach(() => {
    localStorage.clear();
    navigation.url = new URL('http://console.test/');
  });

  it('renders Gateway, Observe, and Spend expanded, Access collapsed, and tucks Agents & Code mode behind More modules', async () => {
    mockCapabilities();
    const { target } = mountSidebar();

    const toggleFor = (label: string) =>
      [...target.querySelectorAll<HTMLButtonElement>('button.section-toggle')].find(
        (button) => button.textContent?.trim() === label
      );

    expect(toggleFor('Gateway')?.getAttribute('aria-expanded')).toBe('true');
    expect(toggleFor('Observe')?.getAttribute('aria-expanded')).toBe('true');
    expect(toggleFor('Spend')?.getAttribute('aria-expanded')).toBe('true');
    expect(toggleFor('Access')?.getAttribute('aria-expanded')).toBe('false');

    const accessListId = toggleFor('Access')?.getAttribute('aria-controls');
    expect(accessListId).toBeTruthy();
    expect(target.querySelector(`#${CSS.escape(accessListId!)}`)?.hasAttribute('hidden')).toBe(true);

    // Toggle Access open and verify aria-expanded & hidden update
    toggleFor('Access')?.click();
    await eventually(() => expect(toggleFor('Access')?.getAttribute('aria-expanded')).toBe('true'));
    expect(target.querySelector(`#${CSS.escape(accessListId!)}`)?.hasAttribute('hidden')).toBe(false);

    // Optional section starts hidden behind More modules
    const moreToggle = target.querySelector<HTMLButtonElement>('button.more-toggle');
    expect(moreToggle?.getAttribute('aria-expanded')).toBe('false');
    const optionalId = moreToggle?.getAttribute('aria-controls');
    expect(target.querySelector(`#${CSS.escape(optionalId!)}`)?.hasAttribute('hidden')).toBe(true);

    moreToggle?.click();
    await eventually(() => expect(moreToggle?.getAttribute('aria-expanded')).toBe('true'));
    expect(target.querySelector(`#${CSS.escape(optionalId!)}`)?.hasAttribute('hidden')).toBe(false);
    expect(toggleFor('Agents & Code mode')?.getAttribute('aria-expanded')).toBe('true');
  });

  it('auto-expands Access when navigating directly to /identity/sso', async () => {
    navigation.url = new URL('http://console.test/identity/sso');
    mockCapabilities();
    const { target } = mountSidebar();

    const accessToggle = [...target.querySelectorAll<HTMLButtonElement>('button.section-toggle')].find(
      (button) => button.textContent?.trim() === 'Access'
    );
    await eventually(() => expect(accessToggle?.getAttribute('aria-expanded')).toBe('true'));
    expect(target.querySelector('a[aria-current="page"]')?.textContent?.trim()).toBe('Identity');
  });

  it('auto-reveals Agents & Code mode when navigating directly to /code-mode', async () => {
    navigation.url = new URL('http://console.test/code-mode');
    mockCapabilities();
    const { target } = mountSidebar();

    const moreToggle = target.querySelector<HTMLButtonElement>('button.more-toggle');
    await eventually(() => expect(moreToggle?.getAttribute('aria-expanded')).toBe('true'));
    expect(target.querySelector('a[aria-current="page"]')?.textContent?.trim()).toBe('Code mode');
  });

  it('shows Agents & Code mode directly without More modules when capabilities mark it active', async () => {
    mockCapabilities({ code_mode_active: true });
    const { target } = mountSidebar();

    await eventually(() => {
      const agentsToggle = [...target.querySelectorAll<HTMLButtonElement>('button.section-toggle')].find(
        (button) => button.textContent?.trim() === 'Agents & Code mode'
      );
      expect(agentsToggle).toBeDefined();
      expect(target.querySelector('button.more-toggle')).toBeNull();
    });
  });
});
