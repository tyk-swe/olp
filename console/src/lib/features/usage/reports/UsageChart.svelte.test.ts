import { expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import UsageChart from './UsageChart.svelte';

it('renders an empty state when there are no usage points', () => {
  const { target } = mountWithState(UsageChart, { points: [] });
  expect(target.textContent).toContain('No usage recorded');
  expect(target.querySelector('svg')).toBeNull();
});
