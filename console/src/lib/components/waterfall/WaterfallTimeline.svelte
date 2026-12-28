<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import InfoPopover from '#lib/components/InfoPopover.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import { SvelteSet } from 'svelte/reactivity';
  import { formatDurationMs, type WaterfallNode, type WaterfallStatus } from './waterfallTree.js';

  let {
    nodes,
    totalDurationMs,
    selectedId = null,
    onSelect,
    truncationNotice = null,
    emptyTitle = 'No timeline entries',
    emptyText = 'Correlated requests and OpenTelemetry spans will appear here once recorded.'
  }: {
    nodes: WaterfallNode[];
    totalDurationMs: number;
    selectedId?: string | null;
    onSelect?: (node: WaterfallNode) => void;
    truncationNotice?: string | null;
    emptyTitle?: string;
    emptyText?: string;
  } = $props();

  const collapsed = new SvelteSet<string>();

  function toggleCollapse(nodeKey: string, event: MouseEvent) {
    event.stopPropagation();
    if (collapsed.has(nodeKey)) {
      collapsed.delete(nodeKey);
    } else {
      collapsed.add(nodeKey);
    }
  }

  interface TimelineTreeNode {
    node: WaterfallNode;
    children: TimelineTreeNode[];
  }

  const treeNodes = $derived.by((): TimelineTreeNode[] => {
    const hasNestedChildren = nodes.some((node) => node.children.length > 0);
    if (hasNestedChildren) {
      const nestedIds: Record<string, true> = {};
      for (const node of nodes) {
        for (const child of node.children) {
          nestedIds[child.id] = true;
        }
      }

      const toTreeNode = (node: WaterfallNode, ancestors: Record<string, true>): TimelineTreeNode => {
        const nextAncestors = { ...ancestors, [node.id]: true as const };
        const children: TimelineTreeNode[] = [];
        for (const child of node.children) {
          if (nextAncestors[child.id]) continue;
          children.push(toTreeNode(child, nextAncestors));
        }
        return { node, children };
      };

      const roots: TimelineTreeNode[] = [];
      for (const node of nodes) {
        if (nestedIds[node.id]) continue;
        roots.push(toTreeNode(node, {}));
      }
      return roots;
    }

    const roots: TimelineTreeNode[] = [];
    const stack: TimelineTreeNode[] = [];
    for (const node of nodes) {
      const item: TimelineTreeNode = { node, children: [] };
      while (stack.length > 0 && node.depth <= stack[stack.length - 1].node.depth) {
        stack.pop();
      }
      if (stack.length > 0) {
        stack[stack.length - 1].children.push(item);
      } else {
        roots.push(item);
      }
      stack.push(item);
    }
    return roots;
  });

  function toggleLabel(node: WaterfallNode, isCollapsed: boolean): string {
    const action = isCollapsed ? 'Expand' : 'Collapse';
    const parts = [node.label];
    if (node.sublabel) {
      parts.push(node.sublabel);
    }
    parts.push(`+${formatDurationMs(node.offsetMs)}`);
    return `${action} ${parts.join(', ')}`;
  }

  function childrenListId(nodeId: string): string {
    return `waterfall-children-${nodeId}`;
  }

  function badgeTone(status: WaterfallStatus): StatusTone {
    switch (status) {
      case 'error':
        return 'danger';
      case 'warning':
        return 'warning';
      case 'ok':
        return 'success';
      default:
        return 'neutral';
    }
  }

  const STATUS_POPOVER_THRESHOLD = 10;

  const rulerTicks = $derived([
    { pct: 0, label: '0 ms', minor: false },
    { pct: 25, label: formatDurationMs(totalDurationMs * 0.25), minor: true },
    { pct: 50, label: formatDurationMs(totalDurationMs * 0.5), minor: false },
    { pct: 75, label: formatDurationMs(totalDurationMs * 0.75), minor: true },
    { pct: 100, label: formatDurationMs(totalDurationMs), minor: false }
  ]);
</script>

{#snippet renderItem(item: TimelineTreeNode)}
  {@const node = item.node}
  {@const isSelected = selectedId === node.id}
  {@const isCollapsed = collapsed.has(node.nodeKey)}
  {@const hasChildren = item.children.length > 0 || node.hasChildren}
  {@const showChildren = item.children.length > 0 && !isCollapsed}
  <li class="waterfall-item">
    <div
      class="waterfall-row"
      class:selected={isSelected}
      class:error-row={node.status === 'error'}
      data-node-id={node.id}
      data-depth={node.depth}
    >
      <div class="col-label" style={`padding-left: ${node.depth * 1.1}rem`}>
        {#if hasChildren}
          <button
            type="button"
            class="toggle-btn"
            aria-expanded={!isCollapsed}
            aria-controls={showChildren ? childrenListId(node.id) : undefined}
            aria-label={toggleLabel(node, isCollapsed)}
            onclick={(event) => toggleCollapse(node.nodeKey, event)}
          >
            <span aria-hidden="true">{isCollapsed ? '▸' : '▾'}</span>
          </button>
        {:else}
          <span class="leaf-spacer" aria-hidden="true"></span>
        {/if}
        <button type="button" class="row-select" aria-pressed={isSelected} onclick={() => onSelect?.(node)}>
          <span class="kind-tag" class:request-tag={node.kind === 'request'}>
            {node.kind === 'request' ? 'REQ' : 'SPAN'}
          </span>
          <span class="node-titles">
            <strong class="node-label">{node.label}</strong>
            {#if node.sublabel}
              <small class="node-sublabel mono">{node.sublabel}</small>
            {/if}
          </span>
        </button>
        {#if node.isOrphan}
          <InfoPopover
            label={`Orphan span details for ${node.label}`}
            text="Parent span not found in this trace"
            tone="warning"
            class="orphan-trigger"
          >
            {#snippet trigger()}
              <span class="orphan-tag">orphan</span>
            {/snippet}
          </InfoPopover>
        {/if}
      </div>

      <div class="col-status">
        <span class="sr-only">Status: </span>
        {#if node.statusText.length > STATUS_POPOVER_THRESHOLD}
          <InfoPopover label={`Status for ${node.label}`} text={node.statusText} mono class="status-trigger">
            {#snippet trigger()}
              <StatusBadge tone={badgeTone(node.status)} class="status-badge">
                <span class="status-badge-text">{node.statusText}</span>
              </StatusBadge>
            {/snippet}
          </InfoPopover>
        {:else}
          <StatusBadge tone={badgeTone(node.status)} class="status-badge">
            <span class="status-badge-text">{node.statusText}</span>
          </StatusBadge>
        {/if}
      </div>

      <div class="col-timeline">
        <span class="sr-only">Starts at +{formatDurationMs(node.offsetMs)}</span>
        <div class="bar-guides" aria-hidden="true">
          {#each rulerTicks as tick (tick.pct)}
            <span
              class="guide"
              class:guide-minor={tick.minor}
              class:guide-end={tick.pct === 100}
              style={tick.pct === 100 ? undefined : `left: ${tick.pct}%`}
            ></span>
          {/each}
        </div>
        <div class="bar-track" aria-hidden="true">
          <div
            class="bar-fill"
            class:bar-error={node.status === 'error'}
            class:bar-warning={node.status === 'warning'}
            class:bar-request={node.kind === 'request' && node.status !== 'error' && node.status !== 'warning'}
            style={`left: ${node.offsetPct}%; width: ${node.widthPct}%`}
          ></div>
        </div>
      </div>

      <div class="col-duration mono">
        <span class="mobile-offset" aria-hidden="true">+{formatDurationMs(node.offsetMs)}</span>
        <InfoPopover
          label={`Timing for ${node.label}`}
          text={`${node.label}: +${formatDurationMs(node.offsetMs)}, duration ${formatDurationMs(node.durationMs)}`}
          class="duration-trigger"
        >
          {#snippet trigger()}
            <span class="sr-only">Duration:</span> {formatDurationMs(node.durationMs)}
          {/snippet}
        </InfoPopover>
      </div>
    </div>

    {#if showChildren}
      <ul class="waterfall-children" id={childrenListId(node.id)}>
        {#each item.children as child (child.node.id)}
          {@render renderItem(child)}
        {/each}
      </ul>
    {/if}
  </li>
{/snippet}

{#if truncationNotice}
  <div class="truncation-banner">
    <Callout tone="warning">{truncationNotice}</Callout>
  </div>
{/if}

{#if nodes.length === 0}
  <EmptyState title={emptyTitle}>{emptyText}</EmptyState>
{:else}
  <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard focus enables horizontal scrolling of the waterfall timeline.) -->
  <div class="card waterfall" tabindex="0" role="region" aria-label="Trace waterfall timeline">
    <div class="waterfall-header">
      <div class="col-label">Operation / span</div>
      <div class="col-status">Status</div>
      <div class="col-timeline">
        <span class="sr-only">Timeline (0 ms to {formatDurationMs(totalDurationMs)})</span>
        <div class="ruler" aria-hidden="true">
          {#each rulerTicks as tick (tick.pct)}
            <span class="tick" class:tick-minor={tick.minor} style={`left: ${tick.pct}%`}>{tick.label}</span>
          {/each}
        </div>
      </div>
      <div class="col-duration">Duration</div>
    </div>

    <ul class="waterfall-rows" aria-label="Timeline rows">
      {#each treeNodes as item (item.node.id)}
        {@render renderItem(item)}
      {/each}
    </ul>
  </div>
{/if}

<style>
  .truncation-banner {
    margin-bottom: var(--space-tight);
  }
  .waterfall {
    --waterfall-col-status: 7rem;
    --waterfall-col-duration: 5.5rem;
    overflow-x: auto;
    overscroll-behavior-inline: contain;
    padding: 0;
  }
  .waterfall:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
  }
  .waterfall-header,
  .waterfall-row {
    display: grid;
    grid-template-columns: minmax(13rem, 2fr) var(--waterfall-col-status) minmax(12rem, 2.5fr) var(
        --waterfall-col-duration
      );
    align-items: center;
    gap: 0.75rem;
    padding: 0.5rem 0.875rem;
  }
  .waterfall-header {
    border-bottom: 1px solid var(--border);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
  }
  .waterfall-rows,
  .waterfall-children {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .waterfall-row {
    border-top: 1px solid var(--border-hairline);
    transition: background var(--duration-press) var(--ease-out);
  }
  .waterfall-rows > .waterfall-item:first-child > .waterfall-row {
    border-top: none;
  }
  .waterfall-row:hover {
    background: var(--surface-hover);
  }
  .waterfall-row.selected {
    background: var(--surface-selected);
    box-shadow: inset 3px 0 0 var(--focus);
  }
  .waterfall-row.error-row {
    background: var(--danger-soft);
  }
  .waterfall-row.error-row.selected {
    box-shadow: inset 3px 0 0 var(--danger);
  }
  .col-label {
    display: flex;
    align-items: center;
    gap: 0.35rem;
    min-width: 0;
  }
  .toggle-btn {
    flex: 0 0 auto;
    width: 1.35rem;
    height: 1.35rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    background: var(--surface);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    line-height: 1;
    cursor: pointer;
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }
  .toggle-btn:hover {
    color: var(--foreground);
    border-color: var(--border-selected);
  }
  .leaf-spacer {
    flex: 0 0 1.35rem;
  }
  .row-select {
    flex: 1 1 auto;
    min-width: 0;
    display: flex;
    align-items: center;
    gap: 0.5rem;
    border: none;
    background: transparent;
    padding: 0.15rem 0;
    color: inherit;
    text-align: left;
    cursor: pointer;
    font: inherit;
  }
  .row-select:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
    border-radius: var(--radius-item);
  }
  .kind-tag {
    flex: 0 0 auto;
    padding: 0.1rem 0.35rem;
    border-radius: var(--radius-item);
    border: 1px solid var(--border);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-family: var(--font-mono);
    font-size: 0.6875rem;
    letter-spacing: 0.02em;
  }
  .kind-tag.request-tag {
    border-color: var(--border-selected);
    color: var(--foreground);
  }
  .node-titles {
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .node-label {
    font-size: var(--text-body-sm);
    font-weight: 500;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .node-sublabel {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .orphan-tag {
    flex: 0 0 auto;
    padding: 0.05rem 0.35rem;
    border-radius: var(--radius-pill);
    background: var(--warning-soft);
    color: var(--warning);
    font-size: 0.6875rem;
  }
  .col-label :global(.orphan-trigger) {
    flex: 0 0 auto;
  }
  .col-duration :global(.duration-trigger) {
    text-decoration: underline dotted var(--border-selected);
    text-underline-offset: 0.18em;
  }
  .col-status {
    display: flex;
    align-items: center;
    min-width: 0;
  }
  .col-status :global(.status-trigger) {
    max-width: 100%;
    min-width: 0;
  }
  .col-status :global(.status-badge) {
    max-width: 100%;
    min-width: 0;
  }
  .status-badge-text {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .col-timeline {
    position: relative;
    display: flex;
    align-items: center;
    align-self: stretch;
    min-width: 0;
    container-type: inline-size;
    container-name: waterfall-timeline;
  }
  .ruler {
    position: relative;
    width: 100%;
    height: 1rem;
  }
  .tick {
    position: absolute;
    top: 0;
    transform: translateX(-50%);
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
  }
  .tick:first-child {
    transform: none;
  }
  .tick:last-child {
    transform: translateX(-100%);
  }
  .bar-guides {
    position: absolute;
    inset: -0.5rem 0;
    pointer-events: none;
  }
  .guide {
    position: absolute;
    top: 0;
    bottom: 0;
    width: 1px;
    background: var(--border-hairline);
  }
  .guide-end {
    right: 0;
  }
  @container waterfall-timeline (max-width: 22rem) {
    .tick-minor,
    .guide-minor {
      display: none;
    }
  }
  .bar-track {
    position: relative;
    z-index: 1;
    width: 100%;
    height: 0.75rem;
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
    overflow: hidden;
  }
  .bar-fill {
    position: absolute;
    top: 0;
    bottom: 0;
    min-width: 4px;
    border-radius: var(--radius-item);
    background: var(--chart);
  }
  .bar-fill.bar-request {
    background: var(--success);
  }
  .bar-fill.bar-warning {
    background: var(--warning);
  }
  .bar-fill.bar-error {
    background: var(--danger);
  }
  .col-duration {
    min-width: 0;
    text-align: right;
    font-size: var(--text-control-sm);
    color: var(--foreground-muted);
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
  }
  .mobile-offset {
    display: none;
    font-size: var(--text-caption);
    color: var(--foreground-subtle);
  }
  @media (max-width: 48rem) {
    .waterfall-header {
      display: none;
    }
    .waterfall-row {
      grid-template-columns: minmax(0, 1fr) auto;
      gap: 0.35rem 0.5rem;
    }
    .col-status {
      max-width: 8.5rem;
      justify-content: flex-end;
    }
    .col-timeline {
      grid-column: 1 / -1;
    }
    .bar-guides {
      display: none;
    }
    .col-duration {
      grid-column: 1 / -1;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 0.5rem;
    }
    .mobile-offset {
      display: inline;
    }
  }
</style>
