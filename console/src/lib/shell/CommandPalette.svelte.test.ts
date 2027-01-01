import { flushSync } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, problem, serve } from '#lib/session/test/transport.js';
import type { PaletteEntry } from '#lib/shell/navigation.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';

const navigation = vi.hoisted(() => ({ goto: vi.fn(async () => {}) }));

vi.mock('$app/navigation', () => ({ goto: navigation.goto }));

const { default: CommandPalette } = await import('./CommandPalette.svelte');

const SEARCH_LABEL = 'Search routes, providers, keys, projects, or pages';

const ENTRIES: readonly PaletteEntry[] = [
  { label: 'Add a provider', href: '/providers/new', group: 'Create', icon: 'provider' },
  { label: 'Create a route', href: '/routes/new', group: 'Create', icon: 'route' },
  { label: 'Overview', href: '/', group: 'Go to', icon: 'overview' },
  { label: 'Routes', href: '/routes', group: 'Gateway', icon: 'route' }
];

beforeEach(() => {
  navigation.goto.mockClear();
  if (!HTMLElement.prototype.scrollIntoView) {
    HTMLElement.prototype.scrollIntoView = () => {};
  }
});

afterEach(() => {
  vi.useRealTimers();
});

describe('CommandPalette', () => {
  it('associates the combobox input with an sr-only label', () => {
    const { target } = mountWithState(CommandPalette, { entries: ENTRIES, onClose: vi.fn() }, { attach: true });

    const input = findControl(target, SEARCH_LABEL);
    const label = target.querySelector(`label[for="${input.id}"]`);

    expect(input.getAttribute('role')).toBe('combobox');
    expect(input.getAttribute('placeholder')).toBe(SEARCH_LABEL);
    expect(input.id).toBeTruthy();
    expect(label).not.toBeNull();
    expect(label?.classList.contains('sr-only')).toBe(true);
  });

  it('toggles aria-expanded, aria-controls, and aria-activedescendant between matching and empty queries', () => {
    const { target } = mountWithState(CommandPalette, { entries: ENTRIES, onClose: vi.fn() }, { attach: true });
    const input = findControl(target, SEARCH_LABEL);
    const listbox = target.querySelector('[role="listbox"]');

    expect(listbox).not.toBeNull();
    expect(input.getAttribute('aria-expanded')).toBe('true');
    expect(input.getAttribute('aria-controls')).toBe(listbox?.id);
    expect(input.getAttribute('aria-activedescendant')).toBe(target.querySelector('[role="option"]')?.id);

    setFieldValue(input, 'no-such-page');

    expect(target.querySelector('[role="listbox"]')).toBeNull();
    expect(input.getAttribute('aria-expanded')).toBe('false');
    expect(input.getAttribute('aria-controls')).toBeNull();
    expect(input.getAttribute('aria-activedescendant')).toBeNull();

    setFieldValue(input, 'overview');

    const restoredListbox = target.querySelector('[role="listbox"]');
    expect(restoredListbox).not.toBeNull();
    expect(input.getAttribute('aria-expanded')).toBe('true');
    expect(input.getAttribute('aria-controls')).toBe(restoredListbox?.id);
    expect(input.getAttribute('aria-activedescendant')).toBe(target.querySelector('[role="option"]')?.id);
  });

  it('keeps only valid ARIA group, presentation, and option elements inside the listbox', () => {
    const { target } = mountWithState(CommandPalette, { entries: ENTRIES, onClose: vi.fn() }, { attach: true });
    const listbox = target.querySelector('[role="listbox"]');

    expect(listbox).not.toBeNull();
    const directChildren = [...(listbox?.children ?? [])];
    expect(directChildren.length).toBeGreaterThan(0);
    for (const child of directChildren) {
      expect(child.getAttribute('role')).toBe('group');
    }

    const paragraphs = [...(listbox?.querySelectorAll('p') ?? [])];
    expect(paragraphs.length).toBeGreaterThan(0);
    for (const paragraph of paragraphs) {
      expect(paragraph.getAttribute('role')).toBe('presentation');
    }

    expect(listbox?.querySelectorAll('[role="option"]').length).toBe(ENTRIES.length);
  });

  it('announces filtered and empty results through a mounted polite status region outside the listbox', () => {
    const { target } = mountWithState(CommandPalette, { entries: ENTRIES, onClose: vi.fn() }, { attach: true });
    const input = findControl(target, SEARCH_LABEL);
    const status = target.querySelector('[role="status"]');

    expect(status).not.toBeNull();
    expect(status?.closest('[role="listbox"]')).toBeNull();
    expect(status?.getAttribute('aria-live')).toBe('polite');
    expect(status?.classList.contains('sr-only')).toBe(true);
    expect(status?.textContent?.trim()).toBe(`${ENTRIES.length} results`);

    setFieldValue(input, 'overview');

    expect(target.querySelector('[role="status"]')).toBe(status);
    expect(status?.classList.contains('sr-only')).toBe(true);
    expect(status?.textContent?.trim()).toBe('1 result');

    setFieldValue(input, 'missing');

    expect(target.querySelector('[role="status"]')).toBe(status);
    expect(status?.closest('[role="listbox"]')).toBeNull();
    expect(status?.classList.contains('sr-only')).toBe(false);
    expect(status?.classList.contains('none')).toBe(true);
    expect(status?.textContent?.trim()).toBe('Nothing matches “missing”');
  });

  it('preserves keyboard navigation and selection on Enter', () => {
    const onClose = vi.fn();
    const { target } = mountWithState(CommandPalette, { entries: ENTRIES, onClose }, { attach: true });
    const input = findControl(target, SEARCH_LABEL);
    const options = [...target.querySelectorAll('[role="option"]')];

    expect(options[0]?.classList.contains('active-option')).toBe(true);
    expect(options[1]?.classList.contains('active-option')).toBe(false);

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }));
    flushSync();

    expect(input.getAttribute('aria-activedescendant')).toBe(options[1]?.id);
    expect(options[1]?.getAttribute('aria-selected')).toBe('true');
    expect(options[0]?.classList.contains('active-option')).toBe(false);
    expect(options[1]?.classList.contains('active-option')).toBe(true);

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
    flushSync();

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(navigation.goto).toHaveBeenCalledWith('/routes/new');
  });

  it('debounces live entity queries by 150ms, renders grouped metadata, and opens canonical detail links on Enter', async () => {
    const requestedPaths: string[] = [];
    serve(
      (request) => {
        const url = new URL(request.url);
        requestedPaths.push(url.pathname);
        if (url.pathname === '/api/v1/routes') {
          return json({
            items: [
              {
                id: 'rt_1234567890',
                slug: 'support-chat',
                project_name: 'Customer Support',
                latest_revision: { id: 'rev_1', revision: 1 }
              }
            ]
          });
        }
        if (url.pathname === '/api/v1/providers') {
          return json({ items: [{ id: 'prov_abcdef1234', name: 'Support Anthropic' }] });
        }
        if (url.pathname === '/api/v1/api-keys') {
          return json({
            items: [{ id: 'key_9876543210', name: 'prod-support-key', project_name: 'Customer Support' }]
          });
        }
        if (url.pathname === '/api/v1/project-memberships') {
          return json({
            items: [
              { id: 'proj_8a4f2c1b99', name: 'Customer Support' },
              { id: 'proj_other12345', name: 'Internal Ops' }
            ]
          });
        }
        return json({ items: [] });
      },
      ['read', 'self']
    );

    const onClose = vi.fn();
    const { target } = mountWithState(
      CommandPalette,
      { entries: ENTRIES, onClose },
      { attach: true, configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
    );
    const input = findControl(target, SEARCH_LABEL);

    // Fewer than 2 non-space characters should not trigger entity queries.
    setFieldValue(input, 's ');
    await new Promise((resolve) => setTimeout(resolve, 180));
    expect(requestedPaths).toEqual([]);

    // 2+ non-space characters trigger debounced live queries.
    setFieldValue(input, 'support');
    expect(requestedPaths).toEqual([]);

    await eventually(() => {
      const options = [...target.querySelectorAll('[role="option"]')].map((el) => el.textContent?.trim());
      expect(options).toContain('support-chat Customer Support');
      expect(options).toContain('Support Anthropic prov_abc');
      expect(options).toContain('prod-support-key Customer Support');
      expect(options).toContain('Customer Support proj_8a4');
    });

    // Non-matching project should be client-filtered out.
    expect(target.textContent).not.toContain('Internal Ops');

    // Scope chip narrows results in place.
    clickButton(target, 'API keys');
    expect([...target.querySelectorAll('[role="group"]')].map((el) => el.getAttribute('aria-label'))).toContain(
      'API keys'
    );
    expect([...target.querySelectorAll('[role="option"]')].map((el) => el.textContent?.trim())).toEqual([
      'prod-support-key Customer Support'
    ]);

    // Selecting live API key with Enter navigates to its canonical detail route.
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
    flushSync();

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(navigation.goto).toHaveBeenCalledWith('/keys/key_9876543210');
  });

  it('skips entity queries and hides groups when the user lacks read permissions', async () => {
    const requestedPaths: string[] = [];
    serve(
      (request) => {
        const url = new URL(request.url);
        requestedPaths.push(url.pathname);
        return json({ items: [] });
      },
      ['usage']
    );

    const { target } = mountWithState(
      CommandPalette,
      { entries: ENTRIES, onClose: vi.fn() },
      { attach: true, configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
    );
    const input = findControl(target, SEARCH_LABEL);

    expect(findButton(target, 'Routes')).toBeUndefined();
    expect(findButton(target, 'Providers')).toBeUndefined();
    expect(findButton(target, 'API keys')).toBeUndefined();
    expect(findButton(target, 'Projects')).toBeUndefined();
    expect(findButton(target, 'All')).toBeDefined();
    expect(findButton(target, 'Pages')).toBeDefined();

    setFieldValue(input, 'route');
    await new Promise((resolve) => setTimeout(resolve, 180));

    expect(requestedPaths).toEqual([]);
    const groups = [...target.querySelectorAll('[role="listbox"] [role="group"]')].map((el) =>
      el.getAttribute('aria-label')
    );
    expect(groups).toEqual(['Create', 'Pages']);
  });

  it('shows inline searching status while live queries run and keeps static page matches interactive', async () => {
    let releaseRoutes!: () => void;
    serve(
      (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/routes') {
          return new Promise<Response>((resolve) => {
            releaseRoutes = () => resolve(json({ items: [] }));
          });
        }
        return json({ items: [] });
      },
      ['read', 'self']
    );

    const onClose = vi.fn();
    const { target } = mountWithState(
      CommandPalette,
      { entries: ENTRIES, onClose },
      { attach: true, configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
    );
    const input = findControl(target, SEARCH_LABEL);

    setFieldValue(input, 'routes');

    // Immediately shows subtle inline searching indicator while debounce / fetch runs
    expect(target.querySelector('.searching-indicator')?.textContent?.trim()).toBe('Searching…');

    // Static page match is immediately interactive before entity query resolves
    const routeOption = [...target.querySelectorAll<HTMLElement>('[role="option"]')].find((el) =>
      el.textContent?.includes('Routes')
    );
    expect(routeOption).toBeDefined();
    routeOption?.click();
    flushSync();

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(navigation.goto).toHaveBeenCalledWith('/routes');
    releaseRoutes?.();
  });

  it('surfaces total entity search failures without "Nothing matches" and recovers on Retry', async () => {
    let shouldFail = true;
    const requestedPaths: string[] = [];
    serve(
      (request) => {
        const url = new URL(request.url);
        requestedPaths.push(url.pathname);
        if (shouldFail) {
          return problem(503, 'Gateway unavailable');
        }
        if (url.pathname === '/api/v1/routes') {
          return json({
            items: [
              {
                id: 'rt_recovered1',
                slug: 'unmatched-route',
                project_name: 'Customer Support',
                latest_revision: { id: 'rev_1', revision: 1 }
              }
            ]
          });
        }
        return json({ items: [] });
      },
      ['read', 'self']
    );

    const onClose = vi.fn();
    const { target } = mountWithState(
      CommandPalette,
      { entries: ENTRIES, onClose },
      { attach: true, configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
    );
    const input = findControl(target, SEARCH_LABEL);

    setFieldValue(input, 'unmatched');

    await eventually(() => {
      const alert = target.querySelector('[role="alert"]');
      expect(alert).not.toBeNull();
      expect(alert?.textContent).toContain('Routes');
      expect(alert?.textContent).toContain('Providers');
      expect(alert?.textContent).toContain('API keys');
      expect(alert?.textContent).toContain('Projects');
    });

    expect(target.querySelector('[role="listbox"]')).toBeNull();
    expect(target.textContent).not.toContain('Nothing matches');
    const status = target.querySelector('[role="status"]');
    expect(status?.classList.contains('sr-only')).toBe(true);
    expect(status?.textContent?.trim()).toBe('');

    const initialRequests = requestedPaths.length;
    expect(initialRequests).toBe(4);

    shouldFail = false;
    clickButton(target, 'Retry');

    await eventually(() => {
      expect(target.querySelector('[role="alert"]')).toBeNull();
      const options = [...target.querySelectorAll('[role="option"]')].map((el) => el.textContent?.trim());
      expect(options).toContain('unmatched-route Customer Support');
    });

    expect(requestedPaths.length).toBe(8);
    expect(onClose).not.toHaveBeenCalled();
  });

  it('keeps partial static and entity matches interactive with valid listbox ARIA when one category fails', async () => {
    serve(
      (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/routes') {
          return problem(503, 'Routes backend unavailable');
        }
        if (url.pathname === '/api/v1/providers') {
          return json({ items: [{ id: 'prov_route1234', name: 'Route Backup Provider' }] });
        }
        return json({ items: [] });
      },
      ['read', 'self']
    );

    const onClose = vi.fn();
    const { target } = mountWithState(
      CommandPalette,
      { entries: ENTRIES, onClose },
      { attach: true, configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
    );
    const input = findControl(target, SEARCH_LABEL);

    setFieldValue(input, 'route');

    await eventually(() => {
      const alert = target.querySelector('[role="alert"]');
      expect(alert).not.toBeNull();
      expect(alert?.textContent).toContain('Routes');
      expect(alert?.textContent).toContain('Routes backend unavailable');
    });

    const alert = target.querySelector('[role="alert"]');
    const listbox = target.querySelector('[role="listbox"]');
    expect(listbox).not.toBeNull();
    expect(alert?.closest('[role="listbox"]')).toBeNull();
    expect(listbox?.querySelector('[role="alert"]')).toBeNull();

    const directChildren = [...(listbox?.children ?? [])];
    expect(directChildren.length).toBeGreaterThan(0);
    for (const child of directChildren) {
      expect(child.getAttribute('role')).toBe('group');
    }

    const optionTexts = [...target.querySelectorAll('[role="option"]')].map((el) => el.textContent?.trim());
    expect(optionTexts).toContain('Route Backup Provider prov_rou');
    expect(optionTexts).toContain('Routes Gateway');

    const staticOption = [...target.querySelectorAll<HTMLElement>('[role="option"]')].find((el) =>
      el.textContent?.includes('Routes')
    );
    expect(staticOption).toBeDefined();
    staticOption?.click();
    flushSync();

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(navigation.goto).toHaveBeenCalledWith('/routes');
  });

  it('hides entity search errors when switching to pages scope or shortening the query below 2 characters', async () => {
    serve(
      (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/routes') {
          return problem(503, 'Routes backend unavailable');
        }
        return json({ items: [] });
      },
      ['read', 'self']
    );

    const { target } = mountWithState(
      CommandPalette,
      { entries: ENTRIES, onClose: vi.fn() },
      { attach: true, configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
    );
    const input = findControl(target, SEARCH_LABEL);

    setFieldValue(input, 'route');

    await eventually(() => {
      expect(target.querySelector('[role="alert"]')).not.toBeNull();
    });

    clickButton(target, 'Pages');
    expect(target.querySelector('[role="alert"]')).toBeNull();

    clickButton(target, 'All');
    await eventually(() => {
      expect(target.querySelector('[role="alert"]')).not.toBeNull();
    });

    setFieldValue(input, 'r ');
    expect(target.querySelector('[role="alert"]')).toBeNull();
  });
});
