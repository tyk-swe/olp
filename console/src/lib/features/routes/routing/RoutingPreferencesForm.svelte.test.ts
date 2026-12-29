import { flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, setFieldValue } from '#test/mount.js';
import RoutingPreferencesForm from './RoutingPreferencesForm.svelte';

const vendors = [
  { id: 'anthropic', name: 'Anthropic', connector: 'anthropic' },
  { id: 'deepseek', name: 'DeepSeek', connector: 'openai' }
];

const providers = [
  { id: '00000000-0000-4000-8000-000000000010', name: 'Anthropic EU', kind: 'anthropic' },
  { id: '00000000-0000-4000-8000-000000000020', name: 'OpenAI Production', kind: 'openai' }
];

function serveCatalog(operations: Parameters<typeof serve>[1] = ['read']) {
  serve(
    routes({
      'GET /api/v1/provider-vendors': () => vendors,
      'GET /api/v1/providers': (request) => {
        const search = new URL(request.url).searchParams.get('search')?.trim().toLowerCase() ?? '';
        const items = search ? providers.filter((p) => p.name.toLowerCase().includes(search)) : providers;
        return { items, next_cursor: null };
      }
    }),
    operations
  );
}

function describedByTexts(root: ParentNode, input: HTMLInputElement): string[] {
  const ids = (input.getAttribute('aria-describedby') ?? '').split(/\s+/).filter(Boolean);
  return ids.map((id) => root.querySelector(`#${CSS.escape(id)}`)?.textContent?.trim() ?? '');
}

function openMoreOptions(target: HTMLElement) {
  const details = target.querySelector<HTMLDetailsElement>('details.advanced');
  if (!details) throw new Error('Missing More routing options details');
  details.open = true;
  details.dispatchEvent(new Event('toggle'));
  flushSync();
}

function key(element: HTMLElement, keyName: string) {
  element.dispatchEvent(new KeyboardEvent('keydown', { key: keyName, bubbles: true, cancelable: true }));
  flushSync();
}

it('renders units with accessible unit labels, searches and selects vendors/connections, and reorders preferred order chips', async () => {
  serveCatalog(['read']);
  const onChange = vi.fn();
  const { target } = mountWithState(
    RoutingPreferencesForm,
    { value: '{"strategy":"price"}', onChange },
    { attach: true }
  );
  openMoreOptions(target);

  const numericExpectations = [
    { label: 'Max input price per million', unit: 'USD / 1M', unitLabel: 'US dollars per million tokens' },
    { label: 'Max output price per million', unit: 'USD / 1M', unitLabel: 'US dollars per million tokens' },
    { label: 'Max unit price', unit: 'USD / unit', unitLabel: 'US dollars per unit' },
    { label: 'Maximum cost per request', unit: 'USD', unitLabel: 'US dollars per request' },
    { label: 'Preferred maximum latency', unit: 'ms', unitLabel: 'milliseconds' },
    { label: 'Preferred minimum throughput', unit: 'tokens/s', unitLabel: 'tokens per second' }
  ];

  for (const { label, unit, unitLabel } of numericExpectations) {
    const input = findControl(target, label, HTMLInputElement);
    const control = input.closest('.form-field-control.has-unit');
    expect(control?.querySelector('.form-field-unit')?.textContent).toBe(unit);
    expect(describedByTexts(target, input)).toContain(unitLabel);
  }

  for (const label of ['Only these vendors or connections', 'Exclude vendors or connections', 'Preferred order']) {
    const input = findControl(target, label, HTMLInputElement);
    expect(input.getAttribute('role')).toBe('combobox');
    expect(input.placeholder).toBe('Search vendors or connections…');
    const descriptions = describedByTexts(target, input).join(' ');
    expect(descriptions).toContain('vendor:<slug>');
    expect(descriptions).toContain('provider:<uuid>');
  }

  setFieldValue(findControl(target, 'Max input price per million', HTMLInputElement), '1.5');
  setFieldValue(findControl(target, 'Preferred maximum latency', HTMLInputElement), '250');

  // Open Only these vendors or connections picker and verify formatted vendor + connection options
  const onlyInput = findControl(target, 'Only these vendors or connections', HTMLInputElement);
  onlyInput.focus();
  flushSync();

  const onlyOptions = await eventually(() => {
    const opts = [...target.querySelectorAll<HTMLLIElement>('[role="option"]')];
    expect(opts.length).toBe(4);
    return opts;
  });
  expect(onlyOptions[0].textContent).toContain('Anthropic');
  expect(onlyOptions[0].textContent).toContain('Vendor');
  expect(onlyOptions[2].textContent).toContain('Anthropic EU');
  expect(onlyOptions[2].textContent).toContain('Provider connection');

  // Select vendor:anthropic and provider:00000000-0000-4000-8000-000000000020
  onlyOptions[0].click();
  flushSync();
  const openaiOption = [...target.querySelectorAll<HTMLLIElement>('[role="option"]')].find((opt) =>
    opt.textContent?.includes('OpenAI Production')
  )!;
  openaiOption.click();
  flushSync();

  // Also allow custom token entry via Enter
  setFieldValue(onlyInput, 'vendor:custom-slug');
  key(onlyInput, 'Enter');

  // Close first picker and select two items in Preferred order, then reorder them
  key(onlyInput, 'Escape');
  const orderInput = findControl(target, 'Preferred order', HTMLInputElement);
  orderInput.focus();
  flushSync();

  await eventually(() => {
    expect(target.querySelectorAll('[role="option"]').length).toBe(4);
  });
  const anthropicEuOption = [...target.querySelectorAll<HTMLLIElement>('[role="option"]')].find((opt) =>
    opt.textContent?.includes('Anthropic EU')
  )!;
  anthropicEuOption.click();
  flushSync();
  const openaiOrderOption = [...target.querySelectorAll<HTMLLIElement>('[role="option"]')].find((opt) =>
    opt.textContent?.includes('OpenAI Production')
  )!;
  openaiOrderOption.click();
  flushSync();

  const beforeReorder = JSON.parse(onChange.mock.calls.at(-1)?.[0] as string) as Record<string, unknown>;
  expect(beforeReorder.order).toEqual([
    'provider:00000000-0000-4000-8000-000000000010',
    'provider:00000000-0000-4000-8000-000000000020'
  ]);

  // Move OpenAI Production left so it becomes first
  const moveLeft = target.querySelector<HTMLButtonElement>('button[aria-label="Move OpenAI Production left"]');
  expect(moveLeft).not.toBeNull();
  expect(moveLeft!.disabled).toBe(false);
  moveLeft!.click();
  flushSync();

  const lastPayload = JSON.parse(onChange.mock.calls.at(-1)?.[0] as string) as Record<string, unknown>;
  expect(lastPayload).toEqual({
    strategy: 'price',
    max_price: { input_per_million: '1.5' },
    preferred_max_latency_ms: 250,
    only: ['vendor:anthropic', 'provider:00000000-0000-4000-8000-000000000020', 'vendor:custom-slug'],
    order: ['provider:00000000-0000-4000-8000-000000000020', 'provider:00000000-0000-4000-8000-000000000010']
  });
});

it('shows Edit as JSON by default for standalone use and hides it when showJsonEditor is false', () => {
  serveCatalog(['read']);
  const standalone = mountWithState(RoutingPreferencesForm, { value: '{}' }, { attach: true });
  openMoreOptions(standalone.target);
  const standaloneSummaries = [...standalone.target.querySelectorAll('summary')].map((el) => el.textContent?.trim());
  expect(standaloneSummaries).toContain('Edit as JSON');

  const embedded = mountWithState(RoutingPreferencesForm, { value: '{}', showJsonEditor: false }, { attach: true });
  openMoreOptions(embedded.target);
  const embeddedSummaries = [...embedded.target.querySelectorAll('summary')].map((el) => el.textContent?.trim());
  expect(embeddedSummaries).not.toContain('Edit as JSON');
});

it('falls back to manual token input when provider list permissions are missing', () => {
  serveCatalog([]);
  const onChange = vi.fn();
  const { target } = mountWithState(RoutingPreferencesForm, { value: '{}', onChange }, { attach: true });
  openMoreOptions(target);

  const onlyInput = findControl(target, 'Only these vendors or connections', HTMLInputElement);
  expect(onlyInput.getAttribute('role')).toBeNull();
  expect(onlyInput.placeholder).toBe('vendor:deepseek, provider:UUID');

  setFieldValue(onlyInput, 'vendor:deepseek, provider:00000000-0000-4000-8000-000000000010');
  const lastPayload = JSON.parse(onChange.mock.calls.at(-1)?.[0] as string) as Record<string, unknown>;
  expect(lastPayload).toEqual({ only: ['vendor:deepseek', 'provider:00000000-0000-4000-8000-000000000010'] });
});
