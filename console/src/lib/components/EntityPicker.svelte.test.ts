import { flushSync, tick } from 'svelte';
import { expect, it, vi } from 'vitest';
import { apiKeyOptions, routeSlugOptions } from '#lib/domain/options.js';
import { personOptions } from '#lib/domain/users/api.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import { staticOptions } from './entityOptions.js';
import EntityPicker from './EntityPicker.svelte';
import entityPickerSource from './EntityPicker.svelte?raw';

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
  expect(target.querySelector('#probe-opt-0')?.classList.contains('active-option')).toBe(true);
  expect(target.querySelector('#probe-opt-1')?.classList.contains('active-option')).toBe(false);

  key(input, 'ArrowDown');
  expect(input.getAttribute('aria-activedescendant')).toBe('probe-opt-1');
  expect(target.querySelector('#probe-opt-0')?.classList.contains('active-option')).toBe(false);
  expect(target.querySelector('#probe-opt-1')?.classList.contains('active-option')).toBe(true);

  key(input, 'ArrowUp');
  expect(input.getAttribute('aria-activedescendant')).toBe('probe-opt-0');
  expect(target.querySelector('#probe-opt-0')?.classList.contains('active-option')).toBe(true);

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

it('keeps the popover open on Tab so keyboard users can reach Clear and Paste an ID instead, then closes on focusout outside', async () => {
  const { target } = render(['access_read'], { value: dana.id });
  const outsideButton = document.createElement('button');
  outsideButton.textContent = 'Outside';
  document.body.append(outsideButton);

  try {
    const input = await eventually(() => {
      const found = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]');
      expect(found).not.toBeNull();
      expect(found?.getAttribute('aria-busy')).toBeNull();
      return found!;
    });

    input.focus();
    flushSync();
    expect(input.getAttribute('aria-expanded')).toBe('true');

    const clearButton = target.querySelector<HTMLButtonElement>('button[aria-label="Clear selection"]')!;
    const manualButton = [...target.querySelectorAll<HTMLButtonElement>('button')].find(
      (btn) => btn.textContent?.trim() === 'Paste an ID instead'
    )!;
    expect(clearButton).not.toBeNull();
    expect(manualButton).not.toBeNull();

    // Pressing Tab does not synchronously close the dropdown
    key(input, 'Tab');
    expect(input.getAttribute('aria-expanded')).toBe('true');

    // Moving focus to Clear button and then Paste an ID instead keeps popover open
    input.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: clearButton }));
    clearButton.focus();
    flushSync();
    expect(input.getAttribute('aria-expanded')).toBe('true');

    clearButton.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: manualButton }));
    manualButton.focus();
    flushSync();
    expect(input.getAttribute('aria-expanded')).toBe('true');

    // Moving focus outside .entity-picker closes the popover
    manualButton.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: outsideButton }));
    outsideButton.focus();
    flushSync();
    expect(input.getAttribute('aria-expanded')).toBe('false');
    expect(target.querySelector('[role="listbox"]')).toBeNull();
  } finally {
    outsideButton.remove();
  }
});

it('restores focus when toggling manual ID mode (input and textarea) and when pressing Escape from inside the picker', async () => {
  const { target } = render(['access_read']);

  const input = await eventually(() => {
    const found = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]');
    expect(found).not.toBeNull();
    expect(found?.getAttribute('aria-busy')).toBeNull();
    return found!;
  });

  // Escape from Paste an ID instead closes the popover and returns focus to combobox input without reopening
  key(input, 'ArrowDown');
  const manualButton = [...target.querySelectorAll<HTMLButtonElement>('button')].find(
    (btn) => btn.textContent?.trim() === 'Paste an ID instead'
  )!;
  manualButton.focus();
  key(manualButton, 'Escape');
  expect(input.getAttribute('aria-expanded')).toBe('false');
  expect(document.activeElement).toBe(input);

  // Activating Paste an ID instead focuses the manual input
  key(input, 'ArrowDown');
  clickButton(target, 'Paste an ID instead');
  await tick();
  const manualInput = target.querySelector<HTMLInputElement>('input#probe.mono');
  expect(manualInput).not.toBeNull();
  expect(document.activeElement).toBe(manualInput);

  // Activating Choose from list returns focus to the combobox input without reopening
  clickButton(target, 'Choose from list');
  await tick();
  const restoredInput = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]');
  expect(restoredInput).not.toBeNull();
  expect(document.activeElement).toBe(restoredInput);
  expect(restoredInput?.getAttribute('aria-expanded')).toBe('false');

  // Multi-select newline delimiter focuses the manual textarea
  const multiSource = staticOptions(() => [{ value: 'route-a', label: 'support-chat' }]);
  const { target: multiTarget } = render([], {
    id: 'multi-probe',
    source: multiSource,
    multiple: true,
    delimiter: '\n',
    emptyLabel: 'Choose routes'
  });
  const multiInput = multiTarget.querySelector<HTMLInputElement>('input#multi-probe[role="combobox"]')!;
  key(multiInput, 'ArrowDown');
  clickButton(multiTarget, 'Paste an ID instead');
  await tick();
  const manualTextarea = multiTarget.querySelector<HTMLTextAreaElement>('textarea#multi-probe.mono');
  expect(manualTextarea).not.toBeNull();
  expect(document.activeElement).toBe(manualTextarea);
});

it('guards aria-controls, names the listbox, and exposes list semantics on selected chips', async () => {
  const source = staticOptions(() => [
    { value: 'route-a', label: 'support-chat', detail: 'Support' },
    { value: 'route-b', label: 'billing-ops', detail: 'Billing' }
  ]);
  const { target } = render([], { source, multiple: true, emptyLabel: 'Choose routes' });

  const input = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]')!;
  expect(input.getAttribute('aria-expanded')).toBe('false');
  expect(input.getAttribute('aria-controls')).toBeNull();

  key(input, 'ArrowDown');
  const listbox = target.querySelector<HTMLUListElement>('ul[role="listbox"]');
  expect(listbox).not.toBeNull();
  expect(listbox?.getAttribute('tabindex')).toBe('-1');
  expect(input.getAttribute('aria-controls')).toBe('probe-listbox');
  expect(listbox?.getAttribute('aria-label')).toBe('Choose routes');

  key(input, 'Enter');
  const chipList = target.querySelector('.chip-list');
  expect(chipList?.getAttribute('role')).toBe('list');
  expect(chipList?.getAttribute('aria-label')).toBe('Selected items');
  const chips = [...target.querySelectorAll('.chip')];
  expect(chips).toHaveLength(1);
  expect(chips[0].getAttribute('role')).toBe('listitem');

  // Empty emptyLabel falls back to 'Options'
  const { target: fallbackTarget } = render([], { id: 'fallback-probe', source, emptyLabel: '' });
  const fallbackInput = fallbackTarget.querySelector<HTMLInputElement>('input#fallback-probe[role="combobox"]')!;
  key(fallbackInput, 'ArrowDown');
  expect(fallbackTarget.querySelector('ul[role="listbox"]')?.getAttribute('aria-label')).toBe('Options');
});

it('scrolls the active option into view on ArrowDown and ArrowUp', async () => {
  const scrollIntoView = vi.fn();
  const originalScrollIntoView = HTMLElement.prototype.scrollIntoView;
  HTMLElement.prototype.scrollIntoView = scrollIntoView;

  try {
    const source = staticOptions(() => [
      { value: 'opt-1', label: 'Option 1' },
      { value: 'opt-2', label: 'Option 2' },
      { value: 'opt-3', label: 'Option 3' }
    ]);
    const { target } = render([], { source, emptyLabel: 'Choose option' });
    const input = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]')!;

    key(input, 'ArrowDown');
    await tick();
    expect(scrollIntoView).toHaveBeenCalledWith({ block: 'nearest' });
    expect(scrollIntoView.mock.contexts.at(-1)).toBe(target.querySelector('#probe-opt-0'));

    scrollIntoView.mockClear();
    key(input, 'ArrowDown');
    expect(scrollIntoView).toHaveBeenCalledExactlyOnceWith({ block: 'nearest' });
    expect(scrollIntoView.mock.contexts[0]).toBe(target.querySelector('#probe-opt-1'));

    scrollIntoView.mockClear();
    key(input, 'ArrowUp');
    expect(scrollIntoView).toHaveBeenCalledExactlyOnceWith({ block: 'nearest' });
    expect(scrollIntoView.mock.contexts[0]).toBe(target.querySelector('#probe-opt-0'));
  } finally {
    HTMLElement.prototype.scrollIntoView = originalScrollIntoView;
  }
});

it('defines forced-colors highlight outlines and listbox scroll padding', () => {
  expect(entityPickerSource).toMatch(/\.picker-listbox\s*\{[^}]*scroll-padding-block:/s);
  expect(entityPickerSource).toContain('class:active-option={index === activeIndex}');
  expect(entityPickerSource).toMatch(
    /@media\s*\(forced-colors:\s*active\)\s*\{[^}]*\.combobox-shell\.is-multiple:focus-within\s*\{\s*outline:\s*2px solid Highlight;\s*outline-offset:\s*-2px;/s
  );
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

  // Load more renders outside ul[role="listbox"], and listbox only owns role="option" children
  const initialListbox = target.querySelector<HTMLUListElement>('ul[role="listbox"]')!;
  const loadMoreButton = findButton(target, 'Load more')!;
  expect(loadMoreButton.closest('[role="listbox"]')).toBeNull();
  expect(loadMoreButton.closest('.picker-popover')).not.toBeNull();
  expect([...initialListbox.children].every((child) => child.getAttribute('role') === 'option')).toBe(true);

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

it('restricts listbox to option children, omits aria-controls when empty or loading, and announces status via persistent live region', async () => {
  const source = staticOptions(() => [
    { value: 'route-a', label: 'support-chat', detail: 'Support' },
    { value: 'route-b', label: 'billing-ops', detail: 'Billing' }
  ]);
  const { target } = render([], { source, emptyLabel: 'Choose routes' });

  const input = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]')!;
  const status = target.querySelector<HTMLParagraphElement>('p.sr-only[role="status"]');
  expect(status).not.toBeNull();
  expect(status?.getAttribute('aria-live')).toBe('polite');
  expect(status?.getAttribute('aria-atomic')).toBe('true');
  expect(status?.closest('[role="listbox"]')).toBeNull();
  expect(status?.textContent?.trim()).toBe('');
  expect(input.getAttribute('aria-controls')).toBeNull();

  // Open with 2 options
  key(input, 'ArrowDown');
  const listbox = target.querySelector<HTMLUListElement>('ul[role="listbox"]');
  expect(listbox).not.toBeNull();
  expect([...(listbox?.children ?? [])].every((child) => child.getAttribute('role') === 'option')).toBe(true);
  expect(input.getAttribute('aria-controls')).toBe('probe-listbox');
  expect(target.querySelector('p.sr-only[role="status"]')).toBe(status);
  expect(status?.textContent?.trim()).toBe('2 options');

  // Filter down to 1 option
  setFieldValue(input, 'billing');
  expect(input.getAttribute('aria-controls')).toBe('probe-listbox');
  expect(status?.textContent?.trim()).toBe('1 option');

  // Filter down to 0 options: listbox unmounts, aria-controls is omitted, live region announces empty state
  setFieldValue(input, 'no-such-route');
  expect(target.querySelector('[role="listbox"]')).toBeNull();
  expect(input.getAttribute('aria-controls')).toBeNull();
  expect(input.getAttribute('aria-activedescendant')).toBeNull();
  expect(target.querySelector('.picker-empty')?.textContent?.trim()).toBe('No matching options');
  expect(target.querySelector('p.sr-only[role="status"]')).toBe(status);
  expect(status?.textContent?.trim()).toBe('No matching options');

  // Closing clears the live region
  key(input, 'Escape');
  expect(input.getAttribute('aria-expanded')).toBe('false');
  expect(input.getAttribute('aria-controls')).toBeNull();
  expect(status?.textContent?.trim()).toBe('');
});

it('announces loading state via live region, hides skeleton from accessibility tree, and defers count during server search', async () => {
  let resolveInitial!: (response: Response) => void;
  let resolveSearch!: (response: Response) => void;
  const { target } = render(['read'], { source: apiKeyOptions, emptyLabel: 'All API keys' }, (request) => {
    const url = new URL(request.url);
    if (url.searchParams.get('q') === 'first') {
      return new Promise<Response>((resolve) => {
        resolveSearch = resolve;
      });
    }
    return new Promise<Response>((resolve) => {
      resolveInitial = resolve;
    });
  });

  const input = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]')!;
  const status = target.querySelector<HTMLParagraphElement>('p.sr-only[role="status"]');
  expect(status).not.toBeNull();
  expect(status?.textContent?.trim()).toBe('');

  // Focus opens popover in loading state without rendering a listbox
  input.dispatchEvent(new FocusEvent('focus', { bubbles: true }));
  flushSync();

  expect(target.querySelector('[role="listbox"]')).toBeNull();
  expect(input.getAttribute('aria-controls')).toBeNull();
  expect(status?.textContent?.trim()).toBe('Loading options…');
  const skeletonWrapper = target.querySelector('.picker-empty');
  expect(skeletonWrapper?.getAttribute('aria-hidden')).toBe('true');
  expect(skeletonWrapper?.querySelector('.skeleton')).not.toBeNull();

  // Resolve initial page with 2 options
  await eventually(() => {
    expect(resolveInitial).toBeTypeOf('function');
  });
  resolveInitial(
    json({
      items: [
        { id: 'k-1', name: 'first-key', project_name: 'Core' },
        { id: 'k-2', name: 'second-key', project_name: 'Core' }
      ]
    })
  );

  await eventually(() => {
    expect(target.querySelector('ul[role="listbox"]')).not.toBeNull();
    expect(input.getAttribute('aria-controls')).toBe('probe-listbox');
    expect(status?.textContent?.trim()).toBe('2 options');
  });

  // Type a query that still matches an already-loaded option while debounced server search is in flight
  setFieldValue(input, 'first');
  expect(target.querySelector('ul[role="listbox"]')).not.toBeNull();
  expect(input.getAttribute('aria-controls')).toBe('probe-listbox');
  expect(status?.textContent?.trim()).toBe('');

  await eventually(() => {
    expect(resolveSearch).toBeTypeOf('function');
  });

  resolveSearch(json({ items: [{ id: 'k-1', name: 'first-key', project_name: 'Core' }] }));

  await eventually(() => {
    expect(status?.textContent?.trim()).toBe('1 option');
  });
});

it('commits custom input on blur when multiple and allowCustom are enabled without duplicating chips or breaking Escape/option selection', () => {
  const valuesChanged = vi.fn<(values: string[]) => void>();
  const source = staticOptions(() => [
    { value: 'checkout-tier-1', label: 'checkout-tier-1' },
    { value: 'batch-jobs', label: 'batch-jobs' }
  ]);
  const { target, picked } = render([], {
    source,
    multiple: true,
    allowCustom: true,
    emptyLabel: 'Search route groups…',
    onvalueschange: valuesChanged
  });
  const outsideButton = document.createElement('button');
  outsideButton.textContent = 'Save';
  document.body.append(outsideButton);

  try {
    const input = target.querySelector<HTMLInputElement>('input#probe[role="combobox"]')!;

    // Typing a custom value and blurring outside commits it as a chip and clears the query
    input.focus();
    setFieldValue(input, '  custom-group-a  ');
    input.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: outsideButton }));
    flushSync();

    expect(picked).toHaveBeenLastCalledWith('custom-group-a');
    expect(valuesChanged).toHaveBeenLastCalledWith(['custom-group-a']);
    expect(target.querySelectorAll('.chip')).toHaveLength(1);
    expect(input.value).toBe('');
    expect(input.getAttribute('aria-expanded')).toBe('false');

    // Typing an already-selected value and blurring avoids duplicate chips and keeps the existing chip
    picked.mockClear();
    valuesChanged.mockClear();
    input.focus();
    setFieldValue(input, 'custom-group-a');
    input.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: outsideButton }));
    flushSync();

    expect(picked).not.toHaveBeenCalled();
    expect(valuesChanged).not.toHaveBeenCalled();
    expect(target.querySelectorAll('.chip')).toHaveLength(1);
    expect(input.value).toBe('');

    // Pressing Escape discards typed custom text even after blurring
    input.focus();
    setFieldValue(input, 'discarded-group');
    key(input, 'Escape');
    input.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: outsideButton }));
    flushSync();

    expect(picked).not.toHaveBeenCalled();
    expect(target.querySelectorAll('.chip')).toHaveLength(1);

    // Clicking a dropdown option via mousedown + click selects the option instead of committing partial query text
    input.focus();
    setFieldValue(input, 'batch');
    const option = target.querySelector<HTMLLIElement>('[role="option"]')!;
    expect(option.textContent).toContain('batch-jobs');
    const mousedown = new MouseEvent('mousedown', { bubbles: true, cancelable: true });
    option.dispatchEvent(mousedown);
    expect(mousedown.defaultPrevented).toBe(true);
    option.click();
    flushSync();

    expect(valuesChanged).toHaveBeenLastCalledWith(['custom-group-a', 'batch-jobs']);
    expect(target.querySelectorAll('.chip')).toHaveLength(2);
    expect(input.value).toBe('');
  } finally {
    outsideButton.remove();
  }
});

it('reorders multi-select chips with left/right buttons and preserves focus when reorderable is enabled', async () => {
  const valuesChanged = vi.fn<(values: string[]) => void>();
  const source = staticOptions(() => [
    { value: 'vendor:anthropic', label: 'Anthropic', detail: 'Vendor' },
    { value: 'provider:eu-1', label: 'Anthropic EU', detail: 'Provider connection' },
    { value: 'provider:us-1', label: 'OpenAI Production', detail: 'Provider connection' }
  ]);
  const { target } = render([], {
    source,
    multiple: true,
    reorderable: true,
    values: ['vendor:anthropic', 'provider:eu-1', 'provider:us-1'],
    emptyLabel: 'Search vendors or connections…',
    onvalueschange: valuesChanged
  });

  const firstLeft = target.querySelector<HTMLButtonElement>('button[aria-label="Move Anthropic left"]')!;
  const firstRight = target.querySelector<HTMLButtonElement>('button[aria-label="Move Anthropic right"]')!;
  const lastRight = target.querySelector<HTMLButtonElement>('button[aria-label="Move OpenAI Production right"]')!;
  expect(firstLeft.disabled).toBe(true);
  expect(firstRight.disabled).toBe(false);
  expect(lastRight.disabled).toBe(true);

  firstRight.click();
  await tick();
  flushSync();

  expect(valuesChanged).toHaveBeenLastCalledWith(['provider:eu-1', 'vendor:anthropic', 'provider:us-1']);
  expect(document.activeElement).toBe(
    target.querySelector<HTMLButtonElement>('button[aria-label="Move Anthropic right"]')
  );

  // Move OpenAI Production left to second place
  target.querySelector<HTMLButtonElement>('button[aria-label="Move OpenAI Production left"]')!.click();
  await tick();
  flushSync();

  expect(valuesChanged).toHaveBeenLastCalledWith(['provider:eu-1', 'provider:us-1', 'vendor:anthropic']);
});
