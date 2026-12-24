import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import { BANNED_COPY_TERMS, FIELDS, SECRETS, SECTION_COPY, SECTIONS } from '#lib/copy/glossary.js';
import { NAVIGATION_SECTIONS } from '#lib/shell/navigationTree.js';

const CONSOLE_README_PATH = fileURLToPath(new URL('../../../README.md', import.meta.url));
const CONSOLE_DOCS_PATH = fileURLToPath(new URL('../../../../docs/use/console.md', import.meta.url));

function collectStrings(value: unknown, prefix = ''): Array<{ path: string; text: string }> {
  if (typeof value === 'string') return [{ path: prefix, text: value }];
  if (value && typeof value === 'object') {
    return Object.entries(value).flatMap(([key, entry]) => collectStrings(entry, prefix ? `${prefix}.${key}` : key));
  }
  return [];
}

describe('copy glossary', () => {
  it('aligns canonical section labels with sidebar navigation tabs', () => {
    const tabLabels = new Map(
      NAVIGATION_SECTIONS.flatMap((section) => section.items)
        .flatMap((item) => item.tabs ?? [])
        .map((leaf) => [leaf.href, leaf.label])
    );

    expect(tabLabels.get('/activity/tasks')).toBe(SECTIONS.agentToAgentTasks);
    expect(tabLabels.get('/budgets/exposure')).toBe(SECTIONS.pendingAgentSpend);
    expect(tabLabels.get('/exports/telemetry')).toBe(SECTIONS.telemetryExports);
  });

  it('contains no empty strings or banned internal backend terms', () => {
    const entries = [
      ...collectStrings(SECTIONS, 'SECTIONS'),
      ...collectStrings(SECTION_COPY, 'SECTION_COPY'),
      ...collectStrings(SECRETS, 'SECRETS'),
      ...collectStrings(FIELDS, 'FIELDS')
    ];

    expect(entries.length).toBeGreaterThan(0);

    for (const { path, text } of entries) {
      expect(text.trim(), `${path} should not be empty`).not.toBe('');
      const lower = text.toLowerCase();
      for (const banned of BANNED_COPY_TERMS) {
        expect(lower, `${path} should not contain banned term "${banned}"`).not.toContain(banned);
      }
    }
  });

  it('keeps field labels under 40 characters and hints to one short sentence', () => {
    for (const [key, field] of Object.entries(FIELDS)) {
      expect(field.label.length, `FIELDS.${key}.label exceeds 40 characters`).toBeLessThan(40);
      expect(field.hint, `FIELDS.${key}.hint should be a single line`).not.toContain('\n');
      expect(field.hint.endsWith('.'), `FIELDS.${key}.hint should end with a period`).toBe(true);
    }
  });

  it('keeps console/README.md free of banned copy terms', () => {
    const readme = readFileSync(CONSOLE_README_PATH, 'utf8').toLowerCase();
    for (const banned of BANNED_COPY_TERMS) {
      expect(readme, `console/README.md should not contain banned term "${banned}"`).not.toContain(banned);
    }
  });

  it('keeps docs/use/console.md synced with every sidebar section label', () => {
    const consoleDocs = readFileSync(CONSOLE_DOCS_PATH, 'utf8');
    for (const section of NAVIGATION_SECTIONS) {
      expect(consoleDocs, `docs/use/console.md should document section "${section.label}"`).toContain(section.label);
    }
  });
});
