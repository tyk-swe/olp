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

    // Region is keyboard focusable for horizontal scrolling.
    const region = target.querySelector<HTMLElement>('.waterfall[role="region"]');
    expect(region).not.toBeNull();
    expect(region?.getAttribute('tabindex')).toBe('0');

    // Column headers are exposed to assistive technology while decorative ruler ticks remain hidden.
    const header = target.querySelector<HTMLElement>('.waterfall-header');
    expect(header).not.toBeNull();
    expect(header?.hasAttribute('aria-hidden')).toBe(false);
    expect(header?.querySelector('.ruler')?.getAttribute('aria-hidden')).toBe('true');
    expect(header?.querySelector('.col-timeline .sr-only')?.textContent).toBe('Timeline (0 ms to 600 ms)');

    // Child row is rendered inside a nested ul controlled by the expanded parent toggle.
    const rootItem = target.querySelector('.waterfall-rows > li.waterfall-item');
    const nestedList = rootItem?.querySelector<HTMLUListElement>(':scope > ul.waterfall-children');
    expect(nestedList).not.toBeNull();
    expect(nestedList?.id).toBe('waterfall-children-root');
    expect(nestedList?.querySelector('[data-node-id="child"]')).not.toBeNull();

    // Status, start offset, and duration have accessible text outside aria-hidden elements.
    const childRow = target.querySelector<HTMLElement>('[data-node-id="child"]');
    expect(childRow?.querySelector('.col-status .sr-only')?.textContent?.trim()).toBe('Status:');
    expect(childRow?.querySelector('.col-timeline .sr-only')?.textContent).toBe('Starts at +100 ms');
    expect(childRow?.querySelector('.bar-track')?.getAttribute('aria-hidden')).toBe('true');
    expect(childRow?.querySelector('.col-duration .sr-only')?.textContent?.trim()).toBe('Duration:');

    // Collapse root hides nested child list and removes aria-controls.
    const toggleBtn = target.querySelector<HTMLButtonElement>(
      'button[aria-label="Collapse Invoke agent, 1111111111111111, +<1 ms"]'
    );
    expect(toggleBtn).not.toBeNull();
    expect(toggleBtn?.getAttribute('aria-expanded')).toBe('true');
    expect(toggleBtn?.getAttribute('aria-controls')).toBe('waterfall-children-root');
    expect(toggleBtn?.querySelector('span[aria-hidden="true"]')?.textContent).toBe('▾');

    flushSync(() => toggleBtn!.click());
    expect(target.querySelectorAll('.waterfall-row')).toHaveLength(1);
    expect(target.querySelector('ul.waterfall-children')).toBeNull();

    // Expand root shows child again.
    const expandBtn = target.querySelector<HTMLButtonElement>(
      'button[aria-label="Expand Invoke agent, 1111111111111111, +<1 ms"]'
    );
    expect(expandBtn).not.toBeNull();
    expect(expandBtn?.getAttribute('aria-expanded')).toBe('false');
    expect(expandBtn?.hasAttribute('aria-controls')).toBe(false);
    expect(expandBtn?.querySelector('span[aria-hidden="true"]')?.textContent).toBe('▸');

    flushSync(() => expandBtn!.click());
    expect(target.querySelectorAll('.waterfall-row')).toHaveLength(2);
    expect(target.querySelector('ul#waterfall-children-root [data-node-id="child"]')).not.toBeNull();

    // Clicking a row calls onSelect.
    const childSelect = target.querySelector<HTMLButtonElement>('[data-node-id="child"] .row-select');
    flushSync(() => childSelect!.click());
    expect(onSelect).toHaveBeenCalledTimes(1);
    expect(onSelect.mock.calls[0][0].id).toBe('child');
  });

  it('disambiguates sibling toggle button labels sharing the same category', () => {
    const tree = buildWaterfallTree([
      {
        id: 'root',
        nodeKey: 'span:root',
        kind: 'span',
        label: 'Invoke agent',
        sublabel: 'aaaa000000000001',
        startMs: 1000,
        endMs: 2000,
        durationMs: 1000,
        status: 'ok',
        statusText: 'OK'
      },
      {
        id: 'tool-1',
        nodeKey: 'span:tool-1',
        parentKey: 'span:root',
        kind: 'span',
        label: 'Execute tool',
        sublabel: 'bbbb000000000001',
        startMs: 1100,
        endMs: 1400,
        durationMs: 300,
        status: 'ok',
        statusText: 'OK'
      },
      {
        id: 'tool-1-child',
        nodeKey: 'span:tool-1-child',
        parentKey: 'span:tool-1',
        kind: 'span',
        label: 'Chat',
        sublabel: 'cccc000000000001',
        startMs: 1150,
        endMs: 1300,
        durationMs: 150,
        status: 'ok',
        statusText: 'OK'
      },
      {
        id: 'tool-2',
        nodeKey: 'span:tool-2',
        parentKey: 'span:root',
        kind: 'span',
        label: 'Execute tool',
        sublabel: 'bbbb000000000002',
        startMs: 1500,
        endMs: 1900,
        durationMs: 400,
        status: 'ok',
        statusText: 'OK'
      },
      {
        id: 'tool-2-child',
        nodeKey: 'span:tool-2-child',
        parentKey: 'span:tool-2',
        kind: 'span',
        label: 'Chat',
        sublabel: 'cccc000000000002',
        startMs: 1550,
        endMs: 1850,
        durationMs: 300,
        status: 'ok',
        statusText: 'OK'
      }
    ]);

    const { target, value: component } = mountState(({ target }) =>
      mount(WaterfallTimeline, { target, props: { nodes: tree.flatNodes, totalDurationMs: tree.totalDurationMs } })
    );
    onTestFinished(() => unmount(component));

    const toggleLabels = Array.from(target.querySelectorAll<HTMLButtonElement>('.toggle-btn')).map((button) =>
      button.getAttribute('aria-label')
    );
    expect(toggleLabels).toEqual([
      'Collapse Invoke agent, aaaa000000000001, +<1 ms',
      'Collapse Execute tool, bbbb000000000001, +100 ms',
      'Collapse Execute tool, bbbb000000000002, +500 ms'
    ]);
    expect(new Set(toggleLabels).size).toBe(3);
  });

  it('falls back cleanly when callers pass flat nodes without populated children', () => {
    const flatOnlyNodes: WaterfallNode[] = [
      {
        id: 'parent-flat',
        nodeKey: 'span:parent-flat',
        kind: 'span',
        label: 'Invoke agent',
        sublabel: null,
        startMs: 1000,
        endMs: 1500,
        durationMs: 500,
        status: 'ok',
        statusText: 'OK',
        depth: 0,
        isOrphan: false,
        hasChildren: true,
        childCount: 1,
        offsetMs: 0,
        offsetPct: 0,
        widthPct: 100,
        children: []
      },
      {
        id: 'child-flat',
        nodeKey: 'span:child-flat',
        parentKey: 'span:parent-flat',
        kind: 'span',
        label: 'Execute tool',
        sublabel: null,
        startMs: 1100,
        endMs: 1300,
        durationMs: 200,
        status: 'ok',
        statusText: 'OK',
        depth: 1,
        isOrphan: false,
        hasChildren: false,
        childCount: 0,
        offsetMs: 100,
        offsetPct: 20,
        widthPct: 40,
        children: []
      }
    ];

    const { target, value: component } = mountState(({ target }) =>
      mount(WaterfallTimeline, { target, props: { nodes: flatOnlyNodes, totalDurationMs: 500 } })
    );
    onTestFinished(() => unmount(component));

    expect(target.querySelectorAll('.waterfall-row')).toHaveLength(2);
    expect(target.querySelector('ul#waterfall-children-parent-flat [data-node-id="child-flat"]')).not.toBeNull();
    const toggleBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Collapse Invoke agent, +<1 ms"]');
    expect(toggleBtn).not.toBeNull();

    flushSync(() => toggleBtn!.click());
    expect(target.querySelectorAll('.waterfall-row')).toHaveLength(1);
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
    expect(timingSr?.textContent).toContain('Starts at +<1 ms');
    expect(row.querySelector('.duration-trigger')?.textContent).toContain('Duration: 250 ms');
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

  it('exposes full long status text via InfoPopover while keeping short statuses non-interactive', () => {
    const tree = buildWaterfallTree([
      {
        id: 'ok-req',
        nodeKey: 'req:ok',
        kind: 'request',
        label: 'support-chat-prod',
        sublabel: 'Generation · openai',
        startMs: 0,
        endMs: 42_500,
        durationMs: 42_500,
        status: 'ok',
        statusText: 'HTTP 200'
      },
      {
        id: 'rate-limit-req',
        nodeKey: 'req:rate-limit',
        parentKey: 'req:ok',
        kind: 'request',
        label: 'support-chat-prod',
        sublabel: 'Generation · openai',
        startMs: 55_000,
        endMs: 110_000,
        durationMs: 55_000,
        status: 'error',
        statusText: 'upstream_rate_limit'
      }
    ]);

    const { target, value: component } = mountState(
      ({ target }) =>
        mount(WaterfallTimeline, { target, props: { nodes: tree.flatNodes, totalDurationMs: tree.totalDurationMs } }),
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    const okRow = target.querySelector('[data-node-id="ok-req"]')!;
    expect(okRow.querySelector('.col-status .status-trigger')).toBeNull();
    expect(okRow.querySelector('.col-status .status-badge-text')?.textContent).toBe('HTTP 200');

    const errRow = target.querySelector('[data-node-id="rate-limit-req"]')!;
    const statusTrigger = errRow.querySelector<HTMLButtonElement>('.col-status .status-trigger')!;
    expect(statusTrigger).not.toBeNull();
    expect(statusTrigger.querySelector('.status-badge-text')?.textContent).toBe('upstream_rate_limit');
    flushSync(() => statusTrigger.click());
    const statusPanel = errRow.querySelector<HTMLDivElement>(`#${statusTrigger.getAttribute('aria-controls')}`)!;
    expect(statusPanel.textContent).toContain('upstream_rate_limit');
  });

  it('renders adaptive minor ruler ticks, matching decorative bar guides, and hidden mobile offset', () => {
    const tree = buildWaterfallTree([
      {
        id: 'span-1',
        nodeKey: 'span:1',
        kind: 'span',
        label: 'Agent workflow',
        startMs: 0,
        endMs: 185_400,
        durationMs: 185_400,
        status: 'ok',
        statusText: 'OK'
      },
      {
        id: 'span-2',
        nodeKey: 'span:2',
        parentKey: 'span:1',
        kind: 'span',
        label: 'Tool execution',
        startMs: 42_500,
        endMs: 97_500,
        durationMs: 55_000,
        status: 'error',
        statusText: 'Error'
      }
    ]);

    const { target, value: component } = mountState(({ target }) =>
      mount(WaterfallTimeline, { target, props: { nodes: tree.flatNodes, totalDurationMs: tree.totalDurationMs } })
    );
    onTestFinished(() => unmount(component));

    const ticks = Array.from(target.querySelectorAll<HTMLSpanElement>('.ruler .tick'));
    expect(ticks.map((el) => el.textContent)).toEqual(['0 ms', '46.35 s', '1m 32.7s', '2m 19.1s', '3m 5.4s']);
    expect(ticks.map((el) => el.classList.contains('tick-minor'))).toEqual([false, true, false, true, false]);

    const childRow = target.querySelector('[data-node-id="span-2"]')!;
    const guidesContainer = childRow.querySelector('.bar-guides');
    expect(guidesContainer?.getAttribute('aria-hidden')).toBe('true');
    const guides = Array.from(childRow.querySelectorAll<HTMLSpanElement>('.bar-guides .guide'));
    expect(guides).toHaveLength(5);
    expect(guides.map((el) => el.classList.contains('guide-minor'))).toEqual([false, true, false, true, false]);
    expect(guides[4].classList.contains('guide-end')).toBe(true);

    const mobileOffset = childRow.querySelector('.col-duration .mobile-offset');
    expect(mobileOffset?.getAttribute('aria-hidden')).toBe('true');
    expect(mobileOffset?.textContent).toBe('+42.50 s');
  });
});
