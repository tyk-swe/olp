import { describe, expect, it } from 'vitest';
import { GUARDRAIL_TYPES } from '#lib/management/enums.js';
import {
  GUARDRAIL_TYPE_GROUPS,
  GUARDRAIL_TYPE_META,
  GUARDRAIL_TYPE_OPTION_GROUPS,
  guardrailTypeLabel
} from './labels.js';

describe('guardrail type label registry', () => {
  it('maps every generated GUARDRAIL_TYPES entry to a non-empty plain-language label and valid group', () => {
    expect(Object.keys(GUARDRAIL_TYPE_META).sort()).toEqual([...GUARDRAIL_TYPES].sort());

    for (const type of GUARDRAIL_TYPES) {
      const meta = GUARDRAIL_TYPE_META[type];
      expect(meta.label.trim()).not.toBe('');
      expect(GUARDRAIL_TYPE_GROUPS).toContain(meta.group);
    }
  });

  it('builds grouped select options in canonical group order while preserving raw enum values', () => {
    expect(GUARDRAIL_TYPE_OPTION_GROUPS.map((group) => group.label)).toEqual([
      'Built-in checks',
      'Gateway and model checks',
      'External providers'
    ]);

    const values = GUARDRAIL_TYPE_OPTION_GROUPS.flatMap((group) => group.options.map((option) => option.value));
    expect(values).toHaveLength(GUARDRAIL_TYPES.length);
    expect(new Set(values)).toEqual(new Set(GUARDRAIL_TYPES));
  });

  it('returns plain-language labels for known types and readable fallbacks for unknown future types', () => {
    expect(guardrailTypeLabel('builtin.pii')).toBe('PII detection');
    expect(guardrailTypeLabel('semantic_guard')).toBe('Semantic guard');
    expect(guardrailTypeLabel('panw_prisma_airs')).toBe('Palo Alto Prisma AIRS');
    expect(guardrailTypeLabel('vendor.future_guard')).toBe('Vendor future guard');
    expect(guardrailTypeLabel('')).toBe('Unknown check');
    expect(guardrailTypeLabel(null)).toBe('Unknown check');
  });
});
