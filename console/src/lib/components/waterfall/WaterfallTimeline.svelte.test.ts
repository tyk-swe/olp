import { flushSync, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { mountState } from '#test/mount.js';
import WaterfallTimeline from './WaterfallTimeline.svelte';
import { buildWaterfallTree, type WaterfallNode } from './waterfallTree.js';

describe('WaterfallTimeline', () => {
  it('renders nested spans, supports collapse/expand, highlights errors, and emits selection', () => {
    const tree = buildWaterfallTree([
      {
        id: 'root',
        nodeKey: 'span:root',
        kind: 'span',
        label: 'Invoke agent',
        sublabel: '1111111111111111',
        startMs: 1000,
        endMs: 1600,
        durationMs: 600,
        status: 'ok',
        statusText: 'OK'
      },
      {
        id: 'child',
        nodeKey: 'span:child',
        parentKey: 'span:root',
        kind: 'span',
        label: 'Execute tool',
        sublabel: '2222222222222222',
        startMs: 1100,
        endMs: 1400,
        durationMs: 300,
        status: 'error',
        statusText: 'Error'
      }
    ]);
    const onSelect = vi.fn<(node: WaterfallNode) => void>();

    const { target, value: component } = mountState(({ target }) =>
      mount(WaterfallTimeline, {
        target,
        props: {
          nodes: tree.flatNodes,
          totalDurationMs: tree.totalDurationMs,
          truncationNotice: 'Showing first 500 of 650 spans.',
          onSelect
        }
      })
    );
    onTestFinished(() => unmount(component));

    expect(target.textContent).toContain('Showing first 500 of 650 spans.');
    expect(target.querySelectorAll('.waterfall-row')).toHaveLength(2);
    expect(target.querySelector('[data-node-id="child"]')?.classList.contains('error-row')).toBe(true);

    // Collapse root hides child.
    const toggleBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Collapse Invoke agent"]');
    expect(toggleBtn).not.toBeNull();
    flushSync(() => toggleBtn!.click());
    expect(target.querySelectorAll('.waterfall-row')).toHaveLength(1);

    // Expand root shows child again.
    const expandBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Expand Invoke agent"]');
    expect(expandBtn).not.toBeNull();
    flushSync(() => expandBtn!.click());
    expect(target.querySelectorAll('.waterfall-row')).toHaveLength(2);

    // Clicking a row calls onSelect.
    const childSelect = target.querySelector<HTMLButtonElement>('[data-node-id="child"] .row-select');
    flushSync(() => childSelect!.click());
    expect(onSelect).toHaveBeenCalledTimes(1);
    expect(onSelect.mock.calls[0][0].id).toBe('child');
  });

  it('exposes orphan span explanation via InfoPopover and span timing outside aria-hidden', () => {
    const tree = buildWaterfallTree([
      {
        id: 'orphan-span',
        nodeKey: 'span:orphan',
        parentKey: 'span:missing-parent',
        kind: 'span',
        label: 'Detached tool call',
        startMs: 1000,
        endMs: 1250,
        durationMs: 250,
        status: 'warning',
        statusText: 'Warning'
      }
    ]);

    const { target, value: component } = mountState(
      ({ target }) =>
        mount(WaterfallTimeline, { target, props: { nodes: tree.flatNodes, totalDurationMs: tree.totalDurationMs } }),
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    const row = target.querySelector('[data-node-id="orphan-span"]')!;
    expect(row.querySelector('.bar-fill')?.getAttribute('title')).toBeNull();

    // Timing text is exposed outside aria-hidden="true".
    const timingSr = row.querySelector('.col-timeline > .sr-only');
    expect(timingSr?.textContent).toContain('duration 250 ms');
    expect(timingSr?.closest('[aria-hidden="true"]')).toBeNull();

    // Orphan tag is an InfoPopover trigger outside .row-select.
    const orphanTrigger = row.querySelector<HTMLButtonElement>('.orphan-trigger')!;
    expect(orphanTrigger.closest('.row-select')).toBeNull();
    expect(orphanTrigger.getAttribute('aria-expanded')).toBe('false');
    flushSync(() => orphanTrigger.click());
    const orphanPanel = row.querySelector<HTMLDivElement>(`#${orphanTrigger.getAttribute('aria-controls')}`)!;
    expect(orphanPanel.textContent).toContain('Parent span not found in this trace');

    // Duration trigger also exposes offset and duration details via InfoPopover.
    const durationTrigger = row.querySelector<HTMLButtonElement>('.duration-trigger')!;
    flushSync(() => durationTrigger.click());
    const durationPanel = row.querySelector<HTMLDivElement>(`#${durationTrigger.getAttribute('aria-controls')}`)!;
    expect(durationPanel.textContent).toContain('Detached tool call: +<1 ms, duration 250 ms');
  });
});
