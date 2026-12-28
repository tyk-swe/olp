import { createRawSnippet } from 'svelte';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { SessionUser } from '#lib/session/api.js';
import { MANAGEMENT_RULES, type Requirement } from '#lib/management/requirements.js';
import { json, serve } from '#lib/session/test/transport.js';
import { mountWithState } from '#test/mount.js';

const navigation = vi.hoisted(() => ({ url: new URL('http://console.test/models') }));

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return navigation.url;
    }
  }
}));

vi.mock('$app/navigation', () => ({ afterNavigate: vi.fn() }));

const { default: AppShell } = await import('./AppShell.svelte');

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

const emptyContent = createRawSnippet(() => ({ render: () => '<div>Content</div>' }));

function mountShell() {
  serve(() => json({}));
  return mountWithState(AppShell, { children: emptyContent, user: ownerUser, onSignOut: vi.fn() });
}

describe('AppShell breadcrumbs', () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it('marks ancestors and parent back link on 3-level tabbed routes while preserving the full trail', () => {
    navigation.url = new URL('http://console.test/models');
    const { target } = mountShell();

    const nav = target.querySelector('nav.crumbs');
    expect(nav?.classList.contains('collapsed-mobile')).toBe(true);

    const items = [...target.querySelectorAll('nav.crumbs ol > li')];
    expect(items).toHaveLength(3);

    expect(items[0].classList.contains('crumb-ancestor')).toBe(true);
    expect(items[0].querySelector('.crumb-label')?.textContent?.trim()).toBe('Gateway');

    expect(items[1].classList.contains('crumb-parent')).toBe(true);
    const parentLink = items[1].querySelector('a');
    expect(parentLink?.getAttribute('href')).toBe('/models');
    expect(parentLink?.querySelector('.crumb-back')).not.toBeNull();
    expect(parentLink?.querySelector('.crumb-label')?.textContent?.trim()).toBe('Models');

    expect(items[2].classList.contains('crumb-ancestor')).toBe(false);
    expect(items[2].classList.contains('crumb-parent')).toBe(false);
    expect(items[2].querySelector('[aria-current="page"]')?.textContent?.trim()).toBe('Provider models');
  });

  it('marks both leading ancestors on 4-level detail routes and keeps immediate parent tab as back link', () => {
    navigation.url = new URL('http://console.test/models/m-123');
    const { target } = mountShell();

    const nav = target.querySelector('nav.crumbs');
    expect(nav?.classList.contains('collapsed-mobile')).toBe(true);

    const items = [...target.querySelectorAll('nav.crumbs ol > li')];
    expect(items).toHaveLength(4);

    expect(items[0].classList.contains('crumb-ancestor')).toBe(true);
    expect(items[1].classList.contains('crumb-ancestor')).toBe(true);
    expect(items[2].classList.contains('crumb-parent')).toBe(true);

    const parentLink = items[2].querySelector('a');
    expect(parentLink?.getAttribute('href')).toBe('/models');
    expect(parentLink?.querySelector('.crumb-back')).not.toBeNull();
    expect(parentLink?.querySelector('.crumb-label')?.textContent?.trim()).toBe('Provider models');

    expect(items[3].querySelector('[aria-current="page"]')?.textContent?.trim()).toBe('Details');
  });

  it('leaves 2-level routes uncollapsed without a mobile back chevron', () => {
    navigation.url = new URL('http://console.test/providers');
    const { target } = mountShell();

    const nav = target.querySelector('nav.crumbs');
    expect(nav?.classList.contains('collapsed-mobile')).toBe(false);

    const items = [...target.querySelectorAll('nav.crumbs ol > li')];
    expect(items).toHaveLength(2);
    expect(target.querySelector('.crumb-ancestor')).toBeNull();
    expect(target.querySelector('.crumb-parent')).toBeNull();
    expect(target.querySelector('.crumb-back')).toBeNull();
    expect(items[0].querySelector('.crumb-label')?.textContent?.trim()).toBe('Gateway');
    expect(items[1].querySelector('[aria-current="page"]')?.textContent?.trim()).toBe('Providers');
  });
});
