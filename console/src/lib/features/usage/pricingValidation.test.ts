import { describe, expect, it } from 'vitest';
import type { Validation } from '#lib/editing/validation.js';
import {
  optionalDecimal,
  tierRows,
  toolFeeRows,
  toolNameText,
  windowsDraft
} from './pricingValidation';

function expectInvalid(
  result: Validation<unknown, never>,
  pattern: string | RegExp
) {
  expect(result.ok).toBe(false);
  if (!result.ok) expect(result.formError).toMatch(pattern);
}

describe('optionalDecimal and toolNameText', () => {
  it('trims valid decimals and rejects negative or malformed values', () => {
    expect(optionalDecimal('   ')).toEqual({ ok: true, value: null });
    expect(optionalDecimal(' 0.125 ')).toEqual({ ok: true, value: '0.125' });
    expect(optionalDecimal('42')).toEqual({ ok: true, value: '42' });
    expectInvalid(optionalDecimal('-1'), 'non-negative decimal');
    expectInvalid(optionalDecimal('1e5'), 'non-negative decimal');
    expectInvalid(optionalDecimal('.5'), 'non-negative decimal');
  });

  it('enforces tool name characters and 64-character bound', () => {
    expect(toolNameText(' web_search_2 ')).toEqual({
      ok: true,
      value: 'web_search_2'
    });
    const maxLen = toolNameText('a' + 'b'.repeat(63));
    expect(maxLen.ok && maxLen.value.length).toBe(64);
    expectInvalid(toolNameText('1bad'), 'Tool names');
    expectInvalid(toolNameText('BadName'), 'Tool names');
    expectInvalid(toolNameText('a' + 'b'.repeat(64)), 'Tool names');
  });
});

describe('toolFeeRows', () => {
  it('ignores blank spare rows and validates names, fees, duplicates, and row limit', () => {
    expect(toolFeeRows([{ name: ' ', fee: ' ' }])).toEqual({
      ok: true,
      value: null
    });
    expect(
      toolFeeRows([
        { name: '', fee: '' },
        { name: ' web_search ', fee: ' 0.01 ' }
      ])
    ).toEqual({ ok: true, value: { web_search: '0.01' } });

    expectInvalid(toolFeeRows([{ name: '', fee: '0.5' }]), 'Enter a tool name');
    expectInvalid(
      toolFeeRows([{ name: 'search', fee: '' }]),
      'Enter a fee for tool search.'
    );
    expectInvalid(
      toolFeeRows([
        { name: 'search', fee: '0.1' },
        { name: 'search', fee: '0.2' }
      ]),
      'listed twice'
    );

    const seventeen = Array.from({ length: 17 }, (_, i) => ({
      name: `tool_${i}`,
      fee: '1'
    }));
    expectInvalid(toolFeeRows(seventeen), 'At most 16 tool fees');
  });
});

describe('tierRows', () => {
  it('validates thresholds, ordering, entry field completeness, and tier limit', () => {
    expect(tierRows([], ['input_per_million'])).toEqual({
      ok: true,
      value: null
    });
    expectInvalid(
      tierRows([{ threshold: '100', rates: {} }], []),
      'enter a rate first'
    );

    const valid = tierRows(
      [
        {
          threshold: '200000',
          rates: { input_per_million: '2.5', output_per_million: '10' }
        },
        {
          threshold: '1000000',
          rates: { input_per_million: '5', output_per_million: '20' }
        }
      ],
      ['input_per_million', 'output_per_million']
    );
    expect(valid).toEqual({
      ok: true,
      value: [
        {
          above_input_tokens: 200000,
          input_per_million: '2.5',
          output_per_million: '10'
        },
        {
          above_input_tokens: 1000000,
          input_per_million: '5',
          output_per_million: '20'
        }
      ]
    });

    expectInvalid(
      tierRows(
        [{ threshold: '0', rates: { input_per_million: '1' } }],
        ['input_per_million']
      ),
      'positive token threshold'
    );

    expectInvalid(
      tierRows(
        [
          { threshold: '500', rates: { input_per_million: '1' } },
          { threshold: '500', rates: { input_per_million: '2' } }
        ],
        ['input_per_million']
      ),
      'strictly increasing'
    );

    expectInvalid(
      tierRows(
        [{ threshold: '100', rates: { input_per_million: '1' } }],
        ['input_per_million', 'output_per_million']
      ),
      'needs a output per million rate'
    );

    const nine = Array.from({ length: 9 }, (_, i) => ({
      threshold: String((i + 1) * 100),
      rates: { input_per_million: '1' }
    }));
    expectInvalid(tierRows(nine, ['input_per_million']), 'At most 8 tiers');
  });
});

describe('windowsDraft', () => {
  it('accepts valid windows including 24:00 end time and sorts days ascending', () => {
    expect(windowsDraft('  ', [])).toEqual({ ok: true, value: null });
    expect(
      windowsDraft('UTC', [
        { days: [], start: '', end: '', multiplier: '' },
        { days: [5, 1, 3], start: '09:00', end: '24:00', multiplier: '1.25' }
      ])
    ).toEqual({
      ok: true,
      value: {
        time_zone: 'UTC',
        periods: [
          { days: [1, 3, 5], start: '09:00', end: '24:00', multiplier: '1.25' }
        ]
      }
    });
  });

  it('rejects missing or unknown time zone, invalid times, empty days, and over 32 periods', () => {
    expectInvalid(
      windowsDraft('', [
        { days: [1], start: '00:00', end: '12:00', multiplier: '1' }
      ]),
      'IANA time zone'
    );

    expectInvalid(
      windowsDraft('Mars/Olympus', [
        { days: [1], start: '00:00', end: '12:00', multiplier: '1' }
      ]),
      'Unknown IANA time zone'
    );

    expectInvalid(windowsDraft('UTC', []), 'at least one window period');

    expectInvalid(
      windowsDraft('UTC', [
        { days: [], start: '00:00', end: '12:00', multiplier: '1' }
      ]),
      'at least one day'
    );

    expectInvalid(
      windowsDraft('UTC', [
        { days: [1], start: '24:00', end: '24:00', multiplier: '1' }
      ]),
      'starts before 24:00'
    );

    expectInvalid(
      windowsDraft('UTC', [
        { days: [1], start: '12:00', end: '12:00', multiplier: '1' }
      ]),
      'ends after it starts'
    );

    expectInvalid(
      windowsDraft('UTC', [
        { days: [1], start: '08:00', end: '10:00', multiplier: '' }
      ]),
      'needs a multiplier'
    );

    const thirtyThree = Array.from({ length: 33 }, () => ({
      days: [1],
      start: '08:00',
      end: '10:00',
      multiplier: '1'
    }));
    expectInvalid(
      windowsDraft('UTC', thirtyThree),
      'At most 32 window periods'
    );
  });
});
