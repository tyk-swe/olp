import { flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { findControl, mountWithState, setFieldValue } from '#test/mount.js';
import RoutingPreferencesForm from './RoutingPreferencesForm.svelte';

function describedByTexts(root: ParentNode, input: HTMLInputElement): string[] {
  const ids = (input.getAttribute('aria-describedby') ?? '').split(/\s+/).filter(Boolean);
  return ids.map((id) => root.querySelector(`#${CSS.escape(id)}`)?.textContent?.trim() ?? '');
}

it('renders units with accessible unit labels on all six numeric fields and selector syntax hints on vendor/provider filters', () => {
  const onChange = vi.fn();
  const { target } = mountWithState(RoutingPreferencesForm, { value: '{"strategy":"price"}', onChange });
  const details = target.querySelector<HTMLDetailsElement>('details.advanced');
  if (!details) throw new Error('Missing More routing options details');
  details.open = true;
  details.dispatchEvent(new Event('toggle'));
  flushSync();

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
    expect(input.placeholder).toBe('vendor:deepseek, provider:UUID');
    const descriptions = describedByTexts(target, input).join(' ');
    expect(descriptions).toContain('vendor:<slug>');
    expect(descriptions).toContain('provider:<uuid>');
  }

  setFieldValue(findControl(target, 'Max input price per million', HTMLInputElement), '1.5');
  setFieldValue(findControl(target, 'Preferred maximum latency', HTMLInputElement), '250');
  setFieldValue(findControl(target, 'Only these vendors or connections', HTMLInputElement), 'vendor:deepseek');

  const lastPayload = JSON.parse(onChange.mock.calls.at(-1)?.[0] as string) as Record<string, unknown>;
  expect(lastPayload).toEqual({
    strategy: 'price',
    max_price: { input_per_million: '1.5' },
    preferred_max_latency_ms: 250,
    only: ['vendor:deepseek']
  });
});
