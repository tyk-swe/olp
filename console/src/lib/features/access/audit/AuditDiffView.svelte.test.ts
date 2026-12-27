import { flushSync } from 'svelte';
import { describe, expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import AuditDiffView from './AuditDiffView.svelte';

describe('AuditDiffView', () => {
  it('filters to changed fields by default, displays counts and StatusBadges, and toggles unchanged fields', () => {
    const { target } = mountWithState(
      AuditDiffView,
      {
        before: { slug: 'gpt-4o', fallback_enabled: false, timeout_ms: 30000, legacy_flag: true },
        after: { slug: 'gpt-4o', fallback_enabled: true, timeout_ms: 45000, retry_count: 2 }
      },
      { attach: true }
    );

    expect(target.textContent).toContain('4 changed · 1 unchanged');

    const toggle = target.querySelector<HTMLButtonElement>('button[role="switch"]');
    expect(toggle).not.toBeNull();
    expect(toggle?.getAttribute('aria-checked')).toBe('true');

    // Unchanged field is hidden by default
    expect(target.textContent).not.toContain('slug');
    expect(target.textContent).toContain('fallback_enabled');
    expect(target.textContent).toContain('timeout_ms');
    expect(target.textContent).toContain('legacy_flag');
    expect(target.textContent).toContain('retry_count');

    // StatusBadge labels and tones
    const badges = [...target.querySelectorAll('.badge')].map((el) => ({
      text: el.textContent?.trim(),
      classes: [...el.classList]
    }));
    expect(badges).toContainEqual(
      expect.objectContaining({ text: 'Modified', classes: expect.arrayContaining(['warning']) })
    );
    expect(badges).toContainEqual(
      expect.objectContaining({ text: 'Removed', classes: expect.arrayContaining(['danger']) })
    );
    expect(badges).toContainEqual(
      expect.objectContaining({ text: 'Added', classes: expect.arrayContaining(['success']) })
    );

    // Toggle Changed only off to inspect unchanged fields
    toggle!.click();
    flushSync();
    expect(toggle?.getAttribute('aria-checked')).toBe('false');
    expect(target.textContent).toContain('slug');
    const allBadges = [...target.querySelectorAll('.badge')].map((el) => el.textContent?.trim());
    expect(allBadges).toContain('Unchanged');
  });

  it('computes line-level diffs for multiline JSON fields so only changed lines are highlighted', () => {
    const { target } = mountWithState(
      AuditDiffView,
      {
        before: { targets: [{ provider: 'prov-openai', model: 'gpt-4o-2026-08', weight: 100 }] },
        after: {
          targets: [
            { provider: 'prov-openai', model: 'gpt-4o-2026-08', weight: 85 },
            { provider: 'prov-anthropic', model: 'claude-sonnet-4-6', weight: 15 }
          ]
        }
      },
      { attach: true }
    );

    const removedLines = [...target.querySelectorAll('.diff-line.is-removed')].map((el) => el.textContent);
    const addedLines = [...target.querySelectorAll('.diff-line.is-added')].map((el) => el.textContent);
    const unchangedLines = [...target.querySelectorAll('.diff-line:not(.is-removed):not(.is-added)')].map(
      (el) => el.textContent
    );

    expect(removedLines.some((line) => line?.includes('- ') && line.includes('"weight": 100'))).toBe(true);
    expect(addedLines.some((line) => line?.includes('+ ') && line.includes('"weight": 85'))).toBe(true);
    expect(addedLines.some((line) => line?.includes('+ ') && line.includes('"provider": "prov-anthropic"'))).toBe(true);
    // Unchanged nested lines are not highlighted
    expect(unchangedLines.some((line) => line?.includes('"provider": "prov-openai"'))).toBe(true);
    expect(removedLines.some((line) => line?.includes('"provider": "prov-openai"'))).toBe(false);
    expect(addedLines.some((line) => line?.includes('"provider": "prov-openai"'))).toBe(false);
  });

  it('shows an empty-change state with a one-click button to reveal unchanged fields when all fields match', () => {
    const { target } = mountWithState(
      AuditDiffView,
      { before: { slug: 'gpt-4o', timeout_ms: 30000 }, after: { slug: 'gpt-4o', timeout_ms: 30000 } },
      { attach: true }
    );

    expect(target.textContent).toContain('0 changed · 2 unchanged');
    expect(target.textContent).toContain('All 2 fields are unchanged.');
    expect(target.querySelector('.diff-grid')).toBeNull();

    const showBtn = [...target.querySelectorAll('button')].find((b) =>
      b.textContent?.includes('Show unchanged fields')
    );
    expect(showBtn).toBeDefined();
    showBtn!.click();
    flushSync();

    expect(target.querySelector('.diff-grid')).not.toBeNull();
    expect(target.textContent).toContain('slug');
    expect(target.textContent).toContain('timeout_ms');
  });

  it('shows empty message when before and after have no fields', () => {
    const { target } = mountWithState(AuditDiffView, { before: null, after: null }, { attach: true });
    expect(target.textContent).toContain('No structured field changes recorded.');
  });
});
