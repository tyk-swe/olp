import { expect, it, vi } from 'vitest';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { mountWithState } from '#test/mount.js';
import SinkTestAction from './SinkTestAction.svelte';

it('exposes the sink name in the trigger button accessible name while preserving the visible label', () => {
  const { target } = mountWithState(SinkTestAction, {
    sinkName: 'production-events',
    runTest: vi.fn(async () => ({ status: 'delivered' as const, duration_ms: 15 }))
  });

  const trigger = target.querySelector('button')!;
  expect(visibleLabel(trigger)).toBe('Send test');
  expect(accessibleName(trigger)).toBe('Send test to production-events');
  expect(labelContentNameMismatches(target)).toEqual([]);
});
