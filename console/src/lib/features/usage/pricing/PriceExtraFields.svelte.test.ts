import { expect, it } from 'vitest';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { mountWithState } from '#test/mount.js';
import PriceExtraFields from './PriceExtraFields.svelte';
import { emptyPriceFields } from './priceEntry.js';

it('gives repeated Remove buttons across all four lists unique accessible names starting with Remove', () => {
  const values = $state({
    ...emptyPriceFields(),
    containerFees: [
      { tier: '1g', fee: '0.03' },
      { tier: '', fee: '0.06' }
    ],
    toolFees: [
      { name: 'web_search', fee: '0.010' },
      { name: '', fee: '0.020' }
    ],
    tiers: [
      { threshold: '1000000', rates: {} },
      { threshold: '', rates: {} }
    ],
    windowPeriods: [
      { days: [1, 2], start: '00:00', end: '08:00', multiplier: '0.75' },
      { days: [6, 7], start: '00:00', end: '24:00', multiplier: '0.50' }
    ]
  });

  const { target } = mountWithState(PriceExtraFields, { canEdit: true, values });

  const removeButtons = [...target.querySelectorAll('button')].filter((el) => visibleLabel(el) === 'Remove');
  expect(removeButtons.map(accessibleName)).toEqual([
    'Remove container tier 1g',
    'Remove container tier 2',
    'Remove tool fee web_search',
    'Remove tool fee 2',
    'Remove input-token tier 1000000',
    'Remove input-token tier 2',
    'Remove window period 1',
    'Remove window period 2'
  ]);
  expect(labelContentNameMismatches(target)).toEqual([]);
});
