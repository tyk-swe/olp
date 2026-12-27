import { describe, expect, it, vi } from 'vitest';
import { labelContentNameMismatches } from '#test/a11y.js';
import { clickButton, mountWithState } from '#test/mount.js';
import ExportMenu from './ExportMenu.svelte';

describe('ExportMenu', () => {
  it('renders clean CSV and JSONL options when there are no unapplied filter changes', () => {
    const onExportCsv = vi.fn();
    const onExportJsonl = vi.fn();

    const { target } = mountWithState(
      ExportMenu,
      { hasUnappliedChanges: false, onExportCsv, onExportJsonl },
      { attach: true }
    );

    const trigger = target.querySelector<HTMLButtonElement>('button[popovertarget]');
    expect(trigger?.textContent?.trim()).toBe('Export');
    expect(target.querySelector('.export-dirty-dot')).toBeNull();
    expect(target.querySelector('.export-notice')).toBeNull();

    clickButton(target, 'Export CSV');
    clickButton(target, 'Export JSONL');
    expect(onExportCsv).toHaveBeenCalledTimes(1);
    expect(onExportJsonl).toHaveBeenCalledTimes(1);
    expect(labelContentNameMismatches(target)).toEqual([]);
  });

  it('shows unapplied-filter indicator, inline notice, apply-and-export, and export-current actions when dirty', () => {
    const onExportCsv = vi.fn();
    const onExportJsonl = vi.fn();
    const onApplyFilters = vi.fn();
    const onApplyAndExportCsv = vi.fn();
    const onApplyAndExportJsonl = vi.fn();

    const { target } = mountWithState(
      ExportMenu,
      {
        hasUnappliedChanges: true,
        onExportCsv,
        onExportJsonl,
        onApplyFilters,
        onApplyAndExportCsv,
        onApplyAndExportJsonl
      },
      { attach: true }
    );

    expect(target.querySelector('.export-dirty-dot')).not.toBeNull();
    expect(target.querySelector('.export-notice')?.textContent).toContain('Unapplied filter changes');

    clickButton(target, 'Apply filters');
    clickButton(target, 'Apply & export CSV');
    clickButton(target, 'Apply & export JSONL');
    clickButton(target, 'Export current CSV');
    clickButton(target, 'Export current JSONL');

    expect(onApplyFilters).toHaveBeenCalledTimes(1);
    expect(onApplyAndExportCsv).toHaveBeenCalledTimes(1);
    expect(onApplyAndExportJsonl).toHaveBeenCalledTimes(1);
    expect(onExportCsv).toHaveBeenCalledTimes(1);
    expect(onExportJsonl).toHaveBeenCalledTimes(1);
    expect(labelContentNameMismatches(target)).toEqual([]);
  });
});
