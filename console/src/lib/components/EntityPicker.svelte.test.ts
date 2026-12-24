import { flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { apiKeyOptions, routeSlugOptions } from '#lib/domain/options.js';
import { personOptions } from '#lib/domain/users/api.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import { staticOptions } from './entityOptions.js';
import EntityPicker from './EntityPicker.svelte';

const dana = {
  id: '00000000-0000-4000-8000-000000000002',
  email: 'dev@example.test',
  display_name: 'Dana Developer',
  role: 'developer',
  access_scope: 'global',
  active: true,
  etag: 'etag',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z'
};

const alex = {
  ...dana,
  id: '00000000-0000-4000-8000-000000000003',
  email: 'ops@example.test',
  display_name: 'Alex Operator'
};

function render(
  operations: Parameters<typeof serve>[1],
  props: Partial<Parameters<typeof EntityPicker>[1]> = {},
  handler?: Parameters<typeof serve>[0]
) {
  serve(
    handler ??
      ((request) =>
        new URL(request.url).pathname === '/api/v1/users' ? json({ items: [dana, alex] }) : json({ items: [] })),
    operations
  );
  const picked = vi.fn<(value: string) => void>();
  const { target } = mountWithState(
    EntityPicker,
    { id: 'probe', source: personOptions, emptyLabel: 'Anyone', onchange: picked, ...props },
    { attach: true, configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
  );
  return { target, picked };
}

function key(element: HTMLElement, keyName: string) {
  element.dispatchEvent(new KeyboardEvent('keydown', { key: keyName, bubbles: true, cancelable: true }));
  flushSync();
}

it('filters options by label, detail, and raw ID and selects via keyboard', async () => {
  const { target, picked } = render(['access_read']);

  const input = await eventually(() => {
    const found = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]');
    expect(found).not.toBeNull();
    expect(found?.getAttribute('aria-busy')).toBeNull();
    return found!;
  });

  // Search by detail (email)
  setFieldValue(input, 'ops@example');
  await eventually(() => {
    const opts = target.querySelectorAll('[role="option"]');
    expect(opts).toHaveLength(1);
    expect(opts[0].textContent).toContain('Alex Operator');
  });

  // Search by raw ID
  setFieldValue(input, '000000000002');
  await eventually(() => {
    const opts = target.querySelectorAll('[role="option"]');
    expect(opts).toHaveLength(1);
    expect(opts[0].textContent).toContain('Dana Developer');
  });

  // Keyboard Enter selects active option
  key(input, 'Enter');
  expect(picked).toHaveBeenCalledExactlyOnceWith(dana.id);
  expect(input.value).toBe('Dana Developer');
  expect(input.getAttribute('aria-expanded')).toBe('false');
});

it('supports ArrowDown, ArrowUp, and Escape keyboard navigation', async () => {
  const { target, picked } = render(['access_read']);

  const input = await eventually(() => {
    const found = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]');
    expect(found).not.toBeNull();
    expect(found?.getAttribute('aria-busy')).toBeNull();
    return found!;
  });

  key(input, 'ArrowDown');
  expect(input.getAttribute('aria-expanded')).toBe('true');
  await eventually(() => expect(input.getAttribute('aria-activedescendant')).toBe('probe-opt-0'));

  key(input, 'ArrowDown');
  expect(input.getAttribute('aria-activedescendant')).toBe('probe-opt-1');

  key(input, 'ArrowUp');
  expect(input.getAttribute('aria-activedescendant')).toBe('probe-opt-0');

  key(input, 'Escape');
  expect(input.getAttribute('aria-expanded')).toBe('false');
  expect(picked).not.toHaveBeenCalled();
});

it('supports multi-select chips, Backspace removal, and delimited values', async () => {
  const valuesChanged = vi.fn<(values: string[]) => void>();
  const source = staticOptions(() => [
    { value: 'route-a', label: 'support-chat', detail: 'Support' },
    { value: 'route-b', label: 'billing-ops', detail: 'Billing' }
  ]);
  const { target, picked } = render([], {
    source,
    multiple: true,
    emptyLabel: 'Choose routes',
    onvalueschange: valuesChanged
  });

  const input = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]')!;
  expect(input).not.toBeNull();

  key(input, 'ArrowDown');
  key(input, 'Enter');
  expect(picked).toHaveBeenLastCalledWith('route-a');
  expect(valuesChanged).toHaveBeenLastCalledWith(['route-a']);
  expect(target.querySelectorAll('.chip')).toHaveLength(1);
  expect(target.querySelector('.chip')?.textContent).toContain('support-chat');

  key(input, 'ArrowDown');
  key(input, 'Enter');
  expect(picked).toHaveBeenLastCalledWith('route-a, route-b');
  expect(valuesChanged).toHaveBeenLastCalledWith(['route-a', 'route-b']);
  expect(target.querySelectorAll('.chip')).toHaveLength(2);

  // Backspace on empty search removes the last chip
  key(input, 'Backspace');
  expect(valuesChanged).toHaveBeenLastCalledWith(['route-a']);
  expect(target.querySelectorAll('.chip')).toHaveLength(1);

  // Clicking the chip remove button removes the remaining chip
  target.querySelector<HTMLButtonElement>('button[aria-label="Remove support-chat"]')!.click();
  flushSync();
  expect(valuesChanged).toHaveBeenLastCalledWith([]);
  expect(target.querySelectorAll('.chip')).toHaveLength(0);
});

it('toggles into Paste an ID instead mode and back to list mode', async () => {
  const { target, picked } = render(['access_read']);

  const input = await eventually(() => {
    const found = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]');
    expect(found).not.toBeNull();
    expect(found?.getAttribute('aria-busy')).toBeNull();
    return found!;
  });

  key(input, 'ArrowDown');
  clickButton(target, 'Paste an ID instead');
  flushSync();

  const manual = target.querySelector<HTMLInputElement>('input#probe.mono');
  expect(manual).not.toBeNull();
  expect(manual?.getAttribute('role')).toBeNull();
  setFieldValue(manual!, 'custom-id');
  expect(picked).toHaveBeenLastCalledWith('custom-id');

  clickButton(target, 'Choose from list');
  flushSync();
  expect(target.querySelector('input#probe[role="combobox"]')).not.toBeNull();
});

it('shows inline error with Retry button on query failure while keeping manual input available', async () => {
  let healthy = false;
  const { target, picked } = render(['access_read'], {}, () =>
    healthy ? json({ items: [dana] }) : json({ title: 'Service unavailable', status: 503 }, 503)
  );

  const input = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]')!;
  expect(input).not.toBeNull();
  key(input, 'ArrowDown');

  await eventually(() => {
    expect(target.querySelector('[role="alert"]')?.textContent).toContain('Service unavailable');
    expect(target.querySelector('input#probe.mono')).not.toBeNull();
  });

  // Manual fallback still works while errored
  setFieldValue(target.querySelector<HTMLInputElement>('input#probe.mono')!, 'manual-uuid');
  expect(picked).toHaveBeenLastCalledWith('manual-uuid');

  // Retry recovers to combobox
  healthy = true;
  clickButton(target, 'Retry');
  await eventually(() => {
    expect(target.querySelector('[role="alert"]')).toBeNull();
    expect(target.querySelector('input#probe[role="combobox"]')).not.toBeNull();
  });
});

it('falls back silently to manual ID input when the role lacks list permission', async () => {
  const { target } = render([]);

  await eventually(() => expect(target.querySelector('input#probe.mono')).not.toBeNull());
  expect(target.querySelector('[role="combobox"]')).toBeNull();
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it('stays idle on mount while closed, displays pre-selected value, and loads one bounded page on focus', async () => {
  const requests: URL[] = [];
  const { target } = render(
    ['read'],
    { source: routeSlugOptions, value: 'support-chat', emptyLabel: 'All routes' },
    (request) => {
      const url = new URL(request.url);
      requests.push(url);
      return json({
        items: [
          { id: 'r1', slug: 'support-chat', project_name: 'Support', latest_revision: { id: 'rev-1', revision: 1 } }
        ]
      });
    }
  );

  const input = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]')!;
  expect(input).not.toBeNull();
  expect(input.value).toBe('support-chat');
  expect(input.getAttribute('aria-busy')).toBeNull();
  expect(requests).toHaveLength(0);

  input.dispatchEvent(new FocusEvent('focus', { bubbles: true }));
  flushSync();

  await eventually(() => {
    expect(target.querySelector('[role="option"]')?.textContent).toContain('support-chat');
  });
  expect(requests).toHaveLength(1);
  expect(requests[0].pathname).toBe('/api/v1/routes');
  expect(requests[0].searchParams.get('limit')).toBe('25');
});

it('debounces server search queries and paginates with Load more button and scroll', async () => {
  const requests: URL[] = [];
  const { target, picked } = render(['read'], { source: apiKeyOptions, emptyLabel: 'All API keys' }, (request) => {
    const url = new URL(request.url);
    requests.push(url);
    const q = url.searchParams.get('q');
    const cursor = url.searchParams.get('cursor');
    if (q === 'billing') {
      return json({ items: [{ id: 'k-billing', name: 'billing-worker', project_name: 'Billing' }] });
    }
    if (cursor === 'c-page-2') {
      return json({ items: [{ id: 'k-2', name: 'second-key', project_name: 'Core' }], next_cursor: 'c-page-3' });
    }
    if (cursor === 'c-page-3') {
      return json({ items: [{ id: 'k-3', name: 'third-key', project_name: 'Core' }] });
    }
    return json({ items: [{ id: 'k-1', name: 'first-key', project_name: 'Core' }], next_cursor: 'c-page-2' });
  });

  expect(requests).toHaveLength(0);
  const input = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]')!;
  input.dispatchEvent(new FocusEvent('focus', { bubbles: true }));
  flushSync();

  await eventually(() => {
    expect(target.querySelectorAll('[role="option"]')).toHaveLength(1);
    expect(findButton(target, 'Load more')).toBeDefined();
  });

  // Click Load more to fetch page 2
  clickButton(target, 'Load more');
  await eventually(() => {
    expect(target.querySelectorAll('[role="option"]')).toHaveLength(2);
    expect(target.textContent).toContain('second-key');
  });

  // Scroll listbox to bottom to fetch page 3
  const listbox = target.querySelector<HTMLUListElement>('ul[role="listbox"]')!;
  Object.defineProperty(listbox, 'scrollHeight', { value: 300, configurable: true });
  Object.defineProperty(listbox, 'clientHeight', { value: 200, configurable: true });
  listbox.scrollTop = 100;
  listbox.dispatchEvent(new Event('scroll'));
  flushSync();

  await eventually(() => {
    expect(target.querySelectorAll('[role="option"]')).toHaveLength(3);
    expect(target.textContent).toContain('third-key');
    expect(findButton(target, 'Load more')).toBeUndefined();
  });

  // Typing sends a debounced server search query
  setFieldValue(input, 'billing');
  await eventually(() => {
    expect(requests.some((url) => url.searchParams.get('q') === 'billing')).toBe(true);
    expect(target.querySelector('[role="option"]')?.textContent).toContain('billing-worker');
  });

  key(input, 'Enter');
  expect(picked).toHaveBeenCalledWith('k-billing');
  expect(input.value).toBe('billing-worker');
});
